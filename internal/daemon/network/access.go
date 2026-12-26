package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
	"google.golang.org/protobuf/proto"
)

// ErrAccessProtected refuses unsafe or unverified host exceptions (D41/D56).
const ErrAccessProtected Code = "container_access_protected"

// ValidateContainerAccess validates the complete replacement before nft is
// touched. A missing/invalid protected set fails closed; names are never resolved.
func ValidateContainerAccess(s *daemonv1.NodeSettings, ownPorts []uint16) ([]netip.AddrPort, error) {
	if len(s.GetContainerAccess()) > 16 || len(s.GetProtectedTuples()) > 64 {
		return nil, ErrAccessProtected
	}
	if len(s.GetContainerAccess()) == 0 {
		return nil, nil
	}
	if len(s.GetProtectedTuples()) == 0 {
		return nil, ErrAccessProtected
	}
	protected := make([]netip.AddrPort, 0, len(s.GetProtectedTuples()))
	wildcard := map[uint16]bool{2375: true, 2376: true}
	for _, p := range ownPorts {
		wildcard[p] = true
	}
	for _, p := range s.GetProtectedTuples() {
		pport := p.GetPort()
		if p == nil || pport == 0 || pport > 65535 {
			return nil, ErrAccessProtected
		}
		port := uint16(pport)
		if p.GetAddress() == "" {
			wildcard[port] = true
			continue
		}
		a, err := netip.ParseAddr(p.GetAddress())
		if err != nil || len(p.GetAddress()) > 45 || a.Is4In6() || a.Zone() != "" || a.IsUnspecified() {
			return nil, ErrAccessProtected
		}
		protected = append(protected, netip.AddrPortFrom(a, port))
	}
	interfaces, err := interfaceAddrs()
	if err != nil {
		return nil, ErrAccessProtected
	}
	local := map[netip.Addr]bool{}
	for _, addr := range interfaces {
		var ip net.IP
		switch v := addr.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if a, ok := netip.AddrFromSlice(ip); ok {
			local[a.Unmap()] = true
		}
	}
	var access []netip.AddrPort
	var refused error
	for _, entry := range s.GetContainerAccess() {
		port := entry.GetPort()
		if entry == nil || port == 0 || port > 65535 || len(entry.GetAddress()) > 45 {
			refused = ErrAccessProtected
			continue
		}
		a, err := netip.ParseAddr(entry.GetAddress())
		if err != nil || !validAccessAddress(a) || !local[a] {
			refused = ErrAccessProtected
			continue
		}
		ap := netip.AddrPortFrom(a, uint16(port))
		if wildcard[ap.Port()] || slices.Contains(protected, ap) {
			refused = ErrAccessProtected
			continue
		}
		access = append(access, ap)
	}
	slices.SortFunc(access, func(a, b netip.AddrPort) int { return a.Compare(b) })
	return slices.Compact(access), refused
}

func validAccessAddress(a netip.Addr) bool {
	if servicedestinations.Contains(servicedestinations.ContainerEgress, a) {
		return false
	}
	return a.IsValid() && a.Zone() == "" && !a.Is4In6() && !a.IsUnspecified() && !a.IsLinkLocalUnicast() && !a.IsMulticast() && !a.IsLoopback() && a.IsGlobalUnicast()
}

// ValidatedSettings drops refused entries while retaining safe exceptions.
func (g *Guard) ValidatedSettings(s *daemonv1.NodeSettings, ownPorts []uint16) (*daemonv1.NodeSettings, error) {
	if s == nil {
		s = &daemonv1.NodeSettings{}
	}
	next := proto.Clone(s).(*daemonv1.NodeSettings)
	access, refused := ValidateContainerAccess(next, ownPorts)
	g.mu.Lock()
	defer g.mu.Unlock()
	next.ContainerAccess = nil
	for _, ap := range access {
		if ap.Port() == g.Config.PanelPort && slices.Contains(g.Config.PanelAddrs, ap.Addr()) {
			refused = ErrAccessProtected
			continue
		}
		next.ContainerAccess = append(next.ContainerAccess, &daemonv1.ContainerAccess{Address: ap.Addr().String(), Port: uint32(ap.Port())})
	}
	return next, refused
}

// AccessStatus returns the node-level diagnostic, independent of server commands.
func (g *Guard) AccessStatus() error { g.mu.Lock(); defer g.mu.Unlock(); return g.accessStatus }

// ConfirmSettings releases the start gate after verified authenticated settings.
func (g *Guard) ConfirmSettings() {
	g.mu.Lock()
	g.settingsReady = true
	g.notifyLocked()
	g.mu.Unlock()
}

// SuspendSettings refuses starts until a subsequent settings delivery verifies.
func (g *Guard) SuspendSettings() {
	g.mu.Lock()
	g.settingsReady = false
	g.notifyLocked()
	g.mu.Unlock()
}

// ReportStaleSettings exposes the current revision without trusting an older snapshot.
func (g *Guard) ReportStaleSettings(received, applied uint64) {
	g.logger().Warn("ignoring stale node settings", "received_settings_revision", received, "applied_settings_revision", applied)
}

// ReportRefusedDNS logs that containers keep Docker's resolvers because the
// configured ones are not allowed.
func (g *Guard) ReportRefusedDNS() {
	g.logger().Warn("node DNS servers refused; containers use Docker's resolvers", "error_code", ErrAccessProtected.Error())
}

// VerifySettings forces read-back even when the exception set is unchanged.
func (g *Guard) VerifySettings(ctx context.Context) error {
	// GetServer may have almost exhausted its two-second RPC budget. Kernel
	// verification owns its bounded lifetime, independent of that caller.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), EgressTimeout)
	defer cancel()
	g.mu.Lock()
	started := g.started
	g.mu.Unlock()
	if !started {
		return ErrUnavailable
	}
	g.Tick(ctx, false)
	if !g.Verified() {
		return ErrUnavailable
	}
	g.mu.Lock()
	mtu := g.Config.MTU
	g.mu.Unlock()
	if mtu != 0 {
		n, err := g.Docker.Network(ctx, NetworkName)
		if err != nil || n == nil {
			return ErrUnavailable
		}
		if n.MTU != mtu {
			current := fmt.Sprint(n.MTU)
			if n.MTU == 0 {
				current = "Docker default"
			}
			err := fmt.Errorf("%w: Halvo bridge MTU is %s, want %d; recreate the bridge during maintenance", ErrUnavailable, current, mtu)
			g.logger().Warn("Halvo bridge MTU differs from node settings", "error", err.Error())
			return err
		}
	}
	return nil
}

// ReportAccessStatus records and logs a node-level settings diagnostic.
func (g *Guard) ReportAccessStatus(err error) {
	g.mu.Lock()
	g.accessStatus = err
	g.mu.Unlock()
	if err != nil {
		g.logger().Warn("container access entries refused", "error_code", err.Error())
	}
	if g.OnAccessStatus != nil {
		g.OnAccessStatus(err)
	}
}

// SetContainerAccess replaces the desired INPUT exceptions. Invalid settings
// revoke previous exceptions; failed rewrites refuse starts until reconciled.
func (g *Guard) SetContainerAccess(ctx context.Context, s *daemonv1.NodeSettings, ownPorts []uint16) error {
	validated, validation := g.ValidatedSettings(s, ownPorts)
	access, _ := ValidateContainerAccess(validated, ownPorts)
	g.ReportAccessStatus(validation)
	g.mu.Lock()
	if slices.Equal(g.access, access) {
		g.mu.Unlock()
		return validation
	}
	g.access = slices.Clone(access)
	g.egressGen++
	started := g.started
	if started {
		g.rewriting++
	}
	g.mu.Unlock()
	if !started {
		return validation
	}
	defer g.doneRewriting()
	if err := g.reapply(); err != nil {
		g.egressFailed(err)
		if !errors.Is(err, errCheckpoint) && !interrupted(err) {
			g.quarantine(ctx)
		}
		g.ReportAccessStatus(ErrUnavailable)
		return ErrUnavailable
	}
	return validation
}
