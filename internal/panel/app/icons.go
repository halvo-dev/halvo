package app

import (
	"context"
	"fmt"
	"net"
	"net/netip"

	"github.com/halvo/halvo/internal/panel/infra"
)

// ownAddresses returns the addresses no icon fetch may reach (TASK-0571):
// the panel's listeners, public URL, database and network interfaces, and
// every node. They are looked up for each fetch, so a changed public URL or a
// new node counts at once. An error refuses the fetch.
func (a *App) ownAddresses(r infra.Resolver) func(ctx context.Context) ([]netip.Addr, error) {
	return func(ctx context.Context) ([]netip.Addr, error) {
		p, err := a.Databases.Client.Protection(ctx)
		if err != nil {
			return nil, err
		}
		out := append([]netip.Addr{}, p.Addresses...)
		for _, d := range p.Deny {
			if !d.Addr().IsUnspecified() {
				out = append(out, d.Addr())
			}
		}
		local, err := net.InterfaceAddrs()
		if err != nil {
			return nil, fmt.Errorf("app: interface addresses: %w", err)
		}
		for _, l := range local {
			if n, ok := l.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok {
					out = append(out, ip.Unmap())
				}
			}
		}
		nodes, err := a.Infra.NodeAddresses(ctx, r)
		if err != nil {
			return nil, err
		}
		return append(out, nodes...), nil
	}
}
