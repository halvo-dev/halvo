package platform

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
)

// newHostNetwork builds and starts the manager of the network mode HOST
// (SPEC-0017 D3). Without --allow-host-network it refuses every start, and a
// server that still runs in the mode is not taken over.
func newHostNetwork(ctx context.Context, c config.Config, rt *docker.Runtime, guard *network.Guard, db *store.Store, owner idmap.IDs, own func() []uint16, logger *slog.Logger) (*hostnet.Manager, error) {
	m := &hostnet.Manager{Allowed: c.AllowHostNetwork, CgroupDriver: rt.CgroupDriver, Host: hostnet.System{}, NFT: macvlan.ExecNFT{},
		HostAddrs: HostAddrs, Panel: guard.Panel, Access: guard.ContainerAccess,
		Allocations: func(ctx context.Context) ([]netip.AddrPort, error) { return server.Allocations(ctx, db) },
		Protected:   protectedPorts(db, own),
		Networks:    rt.BridgeSubnets,
		Resolvers:   hostResolvers(db, hostnet.UpstreamFiles, network.HostHasAddress),
		UID:         uint32(owner.UID), GID: uint32(owner.GID), StateDir: c.StateDir, Logger: logger} //nolint:gosec // idmap bounds the IDs to 32 bits
	if err := m.Start(ctx); err != nil {
		return nil, err
	}
	if c.AllowHostNetwork {
		if err := m.Available(); err != nil {
			logger.Warn("--allow-host-network is set, but this node does not offer the host network mode now", "error", err.Error())
		}
	}
	return m, nil
}

// protectedPorts names the ports of the node that no allocation opens for a
// server in host mode: those of the daemon and of the Docker API, and the
// protected tuples of the panel.
func protectedPorts(db *store.Store, own func() []uint16) func(context.Context) (func(netip.AddrPort) bool, error) {
	return func(ctx context.Context) (func(netip.AddrPort) bool, error) {
		settings, err := db.NodeSettings(ctx)
		if err != nil {
			return nil, err
		}
		deny, err := pullDeny(own(), settings)
		if err != nil {
			return nil, err
		}
		return func(ap netip.AddrPort) bool {
			return slices.ContainsFunc(deny, func(d netip.AddrPort) bool {
				return d.Port() == ap.Port() && (d.Addr().IsUnspecified() || d.Addr() == ap.Addr().Unmap())
			})
		}, nil
	}
}

// hostResolvers returns the DNS servers for servers in host mode: those of the
// node settings, else those that the node itself asks. The guard blocks every
// resolver of the node.
func hostResolvers(db *store.Store, files []string, local func(netip.Addr) (bool, error)) func(context.Context) ([]netip.Addr, error) {
	return func(ctx context.Context) ([]netip.Addr, error) {
		settings, err := db.NodeSettings(ctx)
		if err != nil {
			return nil, err
		}
		if explicit, err := network.ContainerDNS(settings); err != nil || len(explicit) > 0 {
			return explicit, err
		}
		return hostnet.Upstream(files, local)
	}
}

const (
	// portWait bounds how long the daemon waits for a port that a server held.
	// The stop of the server is a safety stop, which has less time.
	portWait  = time.Minute
	portRetry = 250 * time.Millisecond
)

// portHolders finds and stops the servers that hold a port the daemon needs.
type portHolders struct {
	find func(context.Context, netip.AddrPort) ([]string, error)
	stop func(ctx context.Context, serverID string) error
	// allocated are ports that a server may hold: its allocation is not stopped.
	// nil is none, as for the ports of the daemon itself.
	allocated func(context.Context) ([]netip.AddrPort, error)
	logger    *slog.Logger
}

// listen is net.ListenConfig.Listen for a listener of the daemon. A server in
// network mode HOST can take the port while the daemon is down or its address
// changes (SPEC-0017 D3): it is stopped, and the port is tried again until
// portWait. A port that something else holds is an error at once, as in every
// other mode.
func (h portHolders) listen(ctx context.Context, protocol, address string) (net.Listener, error) {
	var config net.ListenConfig
	l, err := config.Listen(ctx, protocol, address)
	if !errors.Is(err, syscall.EADDRINUSE) {
		return l, err
	}
	resolved, rerr := net.ResolveTCPAddr(protocol, address)
	if rerr != nil {
		return nil, err
	}
	ap := netip.AddrPortFrom(resolved.AddrPort().Addr().Unmap(), resolved.AddrPort().Port())
	if !ap.Addr().IsValid() {
		ap = netip.AddrPortFrom(netip.IPv6Unspecified(), ap.Port())
	}
	if h.allocated != nil {
		ports, aerr := h.allocated(ctx)
		if aerr != nil || slices.ContainsFunc(ports, func(p netip.AddrPort) bool { return p.Port() == ap.Port() }) {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, portWait)
	defer cancel()
	retry := time.NewTicker(portRetry)
	defer retry.Stop()
	stopped := map[string]bool{}
	for {
		found, ferr := h.find(ctx, ap)
		if ferr != nil {
			h.logger.Warn("looking for the server that holds a port of the daemon failed", "address", address, "error", ferr.Error())
		}
		for _, id := range found {
			if stopped[id] {
				continue
			}
			h.logger.Error("a server in the host network holds a port of the daemon; stopping it", "address", address, "server_id", id)
			if serr := h.stop(ctx, id); serr != nil {
				h.logger.Error("stopping the server failed", "server_id", id, "error", serr.Error())
				continue
			}
			stopped[id] = true
		}
		if len(found) == 0 && len(stopped) == 0 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-retry.C:
		}
		if l, err = config.Listen(ctx, protocol, address); !errors.Is(err, syscall.EADDRINUSE) {
			return l, err
		}
	}
}
