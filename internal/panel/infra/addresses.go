package infra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"sync"

	"github.com/halvo/halvo/internal/panel/infra/store"
)

// nodeLookups bounds the concurrent DNS lookups of NodeAddresses.
const nodeLookups = 16

// NodeAddresses returns the addresses of every node, for outbound requests
// that must not reach one: what the host of its public URL resolves to and
// the addresses of its allocations. A host name that does not exist has none;
// any other failed lookup is an error, because an address could be missing.
// It does network calls: never inside a transaction.
func (s *Service) NodeAddresses(ctx context.Context, r Resolver) ([]netip.Addr, error) {
	if r == nil {
		r = net.DefaultResolver
	}
	q := store.New(s.pool)
	allocated, err := q.AllAllocationAddresses(ctx)
	if err != nil {
		return nil, fmt.Errorf("infra: allocation addresses: %w", err)
	}
	var out []netip.Addr
	for _, a := range allocated {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return nil, fmt.Errorf("infra: allocation address: %w", err)
		}
		if !ip.IsUnspecified() {
			out = append(out, ip)
		}
	}
	urls, err := q.NodePublicURLs(ctx)
	if err != nil {
		return nil, fmt.Errorf("infra: node URLs: %w", err)
	}
	hosts := make([]string, 0, len(urls))
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("infra: node URL: %w", err)
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
			out = append(out, ip)
		} else {
			hosts = append(hosts, u.Hostname())
		}
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	found, errs := make([][]netip.Addr, len(hosts)), make([]error, len(hosts))
	slots := make(chan struct{}, nodeLookups)
	var wg sync.WaitGroup
	for i, host := range hosts {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			found[i], errs[i] = r.LookupNetIP(ctx, "ip", host)
			if dns, ok := errors.AsType[*net.DNSError](errs[i]); ok && dns.IsNotFound {
				errs[i] = nil
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("infra: resolve nodes: %w", err)
	}
	return append(out, slices.Concat(found...)...), nil
}
