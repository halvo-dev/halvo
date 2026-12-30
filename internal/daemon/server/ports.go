package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// NodeBindingLimit bounds the published bindings of the node (SPEC-0005
// D60, D67): a start or create whose node total would exceed it fails
// node_capacity_exceeded before any Docker call.
const NodeBindingLimit = 4000

// PortOptions are the node facts of SPEC-0005 D12 the start path needs.
type PortOptions struct {
	// OwnPorts are the daemon's API and SFTP ports (never published).
	OwnPorts func() []uint16
	// BridgeIPv6 reports whether the Halvo bridge has an IPv6 subnet.
	BridgeIPv6 bool
	// HostHasAddress replaces network.HostHasAddress (tests).
	HostHasAddress func(netip.Addr) (bool, error)
	// Egress is the egress SNAT of D10/D48 (network.Guard); nil keeps the
	// default egress and refuses a spec with egress_ip.
	Egress Egress
}

// Egress is the D48 part of internal/daemon/network.
type Egress interface {
	SetEgress(serverID string, container, egress netip.Addr) error
	ClearEgress(serverID string) error
}

func (o PortOptions) own() []uint16 {
	if o.OwnPorts == nil {
		return nil
	}
	return o.OwnPorts()
}

func (o PortOptions) hostHas(a netip.Addr) (bool, error) {
	if o.HostHasAddress != nil {
		return o.HostHasAddress(a)
	}
	return network.HostHasAddress(a)
}

// bindings validates ServerSpec.ports with the daemon's own ports and the
// bridge's IPv6 (D12) and the egress address against them (D10). A server in
// the network of the host needs no IPv6 on the bridge, and a server in a network
// of the operator has none at all.
func (a *actor) bindings() ([]runtime.PortBinding, netip.Addr, error) {
	o := a.manager.options.Ports
	b, err := runtime.ValidateBindings(a.spec.GetPorts(), o.own(), runtime.IsHost(a.spec) || o.BridgeIPv6 && !runtime.IsCustom(a.spec))
	if err != nil {
		return nil, netip.Addr{}, err
	}
	egress, err := runtime.ValidateEgress(a.spec.GetEgressIp(), b, o.BridgeIPv6)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	if egress.IsValid() && o.Egress == nil {
		return nil, netip.Addr{}, runtime.Failure("validation_failed")
	}
	return b, egress, nil
}

// checkCapacity refuses a binding set that would take the node over
// NodeBindingLimit with the bindings every other server's container holds
// (D67), before any Docker call.
func (a *actor) checkCapacity(count int) error {
	if count == 0 {
		return nil
	}
	servers, err := a.manager.options.Store.Servers(a.ctx())
	if err != nil {
		return journalError{err}
	}
	total := count
	for _, s := range servers {
		if s.ID != a.record.ID && holdsPorts(s) {
			total += len(s.Ports)
		}
	}
	if total > NodeBindingLimit {
		return runtime.Failure("node_capacity_exceeded")
	}
	return nil
}

// checkAddresses is the start part of § Behavior 3.2: every concrete host
// address (bindings and egress) must be configured on a host interface,
// read once per start; wildcards and 127.0.0.0/8 always pass.
func (a *actor) checkAddresses(b []runtime.PortBinding, egress netip.Addr) error {
	o := a.manager.options.Ports
	seen := map[netip.Addr]bool{}
	check := func(addr netip.Addr) error {
		if !addr.IsValid() || seen[addr] {
			return nil
		}
		seen[addr] = true
		ok, err := o.hostHas(addr)
		if err != nil {
			return runtime.Failure("runtime_failed")
		}
		if !ok {
			return runtime.Failure(string(network.ErrAllocationUnavailable))
		}
		return nil
	}
	for _, p := range b {
		if err := check(p.HostIP); err != nil {
			return err
		}
	}
	return check(egress)
}

// holdsPorts reports whether a stored server's container holds its
// published bindings (Docker binds them from start until the process ends).
func holdsPorts(s *store.Server) bool {
	if s.ContainerID == "" || len(s.Ports) == 0 {
		return false
	}
	switch s.State {
	case daemonv1.ServerState_SERVER_STATE_STARTING, daemonv1.ServerState_SERVER_STATE_RUNNING, daemonv1.ServerState_SERVER_STATE_STOPPING:
		return true
	}
	return false
}

func storeBindings(b []runtime.PortBinding) []store.Binding {
	out := make([]store.Binding, 0, len(b))
	for _, p := range b {
		out = append(out, store.Binding{HostIP: p.HostIP.String(), HostPort: uint32(p.HostPort), ContainerPort: uint32(p.ContainerPort), Primary: p.Primary})
	}
	return out
}

func protoBindings(b []store.Binding) []*daemonv1.PortBinding {
	out := make([]*daemonv1.PortBinding, 0, len(b))
	for _, p := range b {
		out = append(out, &daemonv1.PortBinding{HostIp: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Primary: p.Primary})
	}
	return out
}

// PortSetHash is the D70 encoding of a binding set: sorted by (host_ip as
// bytes, host_port, container_port, primary), one line
// "<host_ip>|<host_port>|<container_port>|<0|1>\n" each, the lowercase hex
// SHA-256 of the concatenation.
func PortSetHash(b []store.Binding) string {
	sorted := slices.Clone(b)
	slices.SortFunc(sorted, func(x, y store.Binding) int {
		if c := strings.Compare(x.HostIP, y.HostIP); c != 0 {
			return c
		}
		if c := cmp.Compare(x.HostPort, y.HostPort); c != 0 {
			return c
		}
		if c := cmp.Compare(x.ContainerPort, y.ContainerPort); c != 0 {
			return c
		}
		switch {
		case x.Primary == y.Primary:
			return 0
		case !x.Primary:
			return -1
		}
		return 1
	})
	var sb strings.Builder
	for _, p := range sorted {
		primary := "0"
		if p.Primary {
			primary = "1"
		}
		sb.WriteString(p.HostIP + "|" + strconv.FormatUint(uint64(p.HostPort), 10) + "|" + strconv.FormatUint(uint64(p.ContainerPort), 10) + "|" + primary + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

// appliedPorts is HelloRequest.applied_ports (D44, D60): one entry per
// known server with the bindings its current container holds; a server
// without a running container reports no container and no bindings.
func appliedPorts(servers []*store.Server) []*daemonv1.ServerPorts {
	out := make([]*daemonv1.ServerPorts, 0, len(servers))
	for _, s := range servers {
		if len(s.Spec) == 0 {
			continue
		}
		entry := &daemonv1.ServerPorts{ServerId: s.ID}
		if s.ContainerID != "" && isUp(s.State) {
			entry.ContainerId = s.ContainerID
			entry.Ports = protoBindings(s.Ports)
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(x, y *daemonv1.ServerPorts) int { return strings.Compare(x.GetServerId(), y.GetServerId()) })
	return out
}

func isUp(state daemonv1.ServerState) bool {
	return state == daemonv1.ServerState_SERVER_STATE_STARTING || state == daemonv1.ServerState_SERVER_STATE_RUNNING || state == daemonv1.ServerState_SERVER_STATE_STOPPING
}

// setEgress installs the container's SNAT rule after it has its bridge
// address and before the start counts as applied (§ Behavior 3.4).
func (a *actor) setEgress(id string, egress netip.Addr) error {
	o := a.manager.options.Ports
	if !egress.IsValid() {
		return nil
	}
	addresser, ok := a.manager.options.Runtime.(runtime.Addresser)
	if !ok || o.Egress == nil {
		return runtime.Failure("network_unavailable")
	}
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	v4, v6, err := addresser.BridgeAddrs(ctx, id)
	if err != nil {
		return runtime.Failure("network_unavailable")
	}
	container := v4
	if egress.Is6() {
		container = v6
	}
	if !container.IsValid() {
		return runtime.Failure(string(network.ErrAllocationUnavailable))
	}
	if err = o.Egress.SetEgress(a.record.ID, container, egress); err != nil {
		return runtime.Failure("network_unavailable")
	}
	return nil
}

// clearEgress drops the server's SNAT rule (the container stopped or was
// removed); failures leave the rule for the verifier (logged). The
// container's staging mounts go with it (SPEC-0011 D31).
func (a *actor) clearEgress() {
	a.releaseMounts()
	// SPEC-0013 D7: the sandbox goes after the server container.
	a.releaseNetwork()
	if e := a.manager.options.Ports.Egress; e != nil {
		if err := e.ClearEgress(a.record.ID); err != nil {
			a.manager.options.Logger.Warn("egress rule not removed; the firewall verifier handles it", "server_id", a.record.ID, "error", err.Error())
		}
	}
}

// startRefused finishes a start whose Docker start failed with a catalog
// code: the container is confirmed gone (removed if it is left, never
// running), the published bindings and the admission are released, the
// server is journaled offline and the start (or restart) fails with code.
// A container that still runs is an observation fault (isolate).
func (a *actor) startRefused(c *store.Command, fresh bool, code string) error {
	observed, err := a.observe()
	if err != nil {
		return err
	}
	if observed != nil && observed.Running {
		return runtime.Failure("runtime_failed")
	}
	if observed != nil {
		ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
		err = a.manager.options.Runtime.Remove(ctx, observed.ID)
		cancel()
		if err != nil {
			return err
		}
	}
	a.record.ContainerID, a.record.Ports, a.record.ReadyAt = "", nil, time.Time{}
	if fresh {
		a.manager.options.Admission.Release(a.record.ID)
	}
	a.dropRunning()
	a.clearEgress()
	if err = a.commit(nil, a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)); err != nil {
		return err
	}
	return a.failStart(c, code)
}
