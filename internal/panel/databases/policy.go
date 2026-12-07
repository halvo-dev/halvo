package databases

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Resolver provides DNS answers; safehttp independently re-resolves at dial time.
type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Protection is the D56/D65 snapshot. Wildcard denies are re-evaluated against
// local interfaces by safehttp for every connection, including after DNS changes.
type Protection struct {
	Deny      []netip.AddrPort
	Addresses []netip.Addr
}

// Tuples translates policy wildcards to the frozen NodeSettings representation:
// empty address, never an unspecified literal (P1). Public/DSN addresses are
// expanded at each wildcard port as well as the explicit listener tuples.
func (p Protection) Tuples() ([]*daemonv1.ProtectedTuple, error) {
	set := map[string]*daemonv1.ProtectedTuple{}
	add := func(address string, port uint16) {
		key := address + ":" + strconv.Itoa(int(port))
		set[key] = &daemonv1.ProtectedTuple{Address: address, Port: uint32(port)}
	}
	for _, tuple := range p.Deny {
		if tuple.Addr().IsUnspecified() {
			add("", tuple.Port())
			for _, a := range p.Addresses {
				add(a.Unmap().String(), tuple.Port())
			}
		} else {
			add(tuple.Addr().Unmap().String(), tuple.Port())
		}
	}
	if len(set) > 64 {
		return nil, fmt.Errorf("databases: too many protected tuples")
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*daemonv1.ProtectedTuple, 0, len(keys))
	for _, k := range keys {
		out = append(out, set[k])
	}
	return out, nil
}

// ProtectedConfig describes the real listeners and live PostgreSQL connection.
type ProtectedConfig struct {
	Listeners    []string
	PublicURL    *url.URL
	DSNEndpoints []Endpoint
	Resolver     Resolver
}

// Endpoint records the reachable port, including Docker/NAT/pgbouncer ports
// which differ from PostgreSQL's own current_setting('port').
type Endpoint struct {
	Host string
	Port uint16
}

func resolve(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	if r == nil {
		r = net.DefaultResolver
	}
	a, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(a) == 0 || len(a) > 64 {
		return nil, unreachable()
	}
	return a, nil
}

// DiscoverProtection reads actual PostgreSQL settings, never a guessed 5432.
// It must run outside write transactions, at startup and settings publication.
func DiscoverProtection(ctx context.Context, q db.DBTX, c ProtectedConfig) (Protection, error) {
	var portString, listens string
	if err := q.QueryRow(ctx, `SELECT current_setting('port'), current_setting('listen_addresses')`).Scan(&portString, &listens); err != nil {
		return Protection{}, err
	}
	pn, err := strconv.ParseUint(portString, 10, 16)
	if err != nil || pn == 0 || len(c.Listeners) == 0 {
		return Protection{}, fmt.Errorf("databases: invalid protected configuration")
	}
	p := Protection{}
	add := func(host string, port uint16) error {
		if host == "" || host == "*" {
			p.Deny = append(p.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port))
			return nil
		}
		as, err := resolve(ctx, c.Resolver, host)
		if err != nil {
			return err
		}
		for _, a := range as {
			p.Deny = append(p.Deny, netip.AddrPortFrom(a.Unmap(), port))
		}
		return nil
	}
	ports := []uint16{uint16(pn)}
	for _, listener := range c.Listeners {
		host, port, err := net.SplitHostPort(listener)
		if err != nil {
			return Protection{}, fmt.Errorf("databases: invalid panel listener")
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return Protection{}, fmt.Errorf("databases: invalid panel listener port")
		}
		ports = append(ports, uint16(n))
		if err := add(host, uint16(n)); err != nil {
			return Protection{}, err
		}
	}
	for _, host := range strings.Split(listens, ",") {
		if err := add(strings.TrimSpace(host), uint16(pn)); err != nil {
			return Protection{}, err
		}
	}
	hosts := []string{}
	for _, endpoint := range c.DSNEndpoints {
		if endpoint.Port == 0 {
			return Protection{}, fmt.Errorf("databases: invalid DSN port")
		}
		hosts = append(hosts, endpoint.Host)
		ports = append(ports, endpoint.Port)
	}
	if c.PublicURL != nil {
		hosts = append(hosts, c.PublicURL.Hostname())
		port := c.PublicURL.Port()
		if port == "" {
			switch c.PublicURL.Scheme {
			case "https":
				port = "443"
			case "http":
				port = "80"
			default:
				return Protection{}, fmt.Errorf("databases: invalid public URL scheme")
			}
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return Protection{}, fmt.Errorf("databases: invalid public URL port")
		}
		ports = append(ports, uint16(n))
	}
	for _, host := range hosts {
		if strings.HasPrefix(host, "/") {
			continue
		} // PostgreSQL Unix socket directory
		as, err := resolve(ctx, c.Resolver, host)
		if err != nil {
			return Protection{}, err
		}
		for _, a := range as {
			p.Addresses = append(p.Addresses, a.Unmap())
		}
	}
	// ProtectedAddresses requires a wildcard for every protected port: public
	// NAT addresses must stay protected even when absent from local interfaces.
	for _, port := range ports {
		p.Deny = append(p.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port))
	}
	return p, nil
}

func (p Protection) policy() safehttp.DialPolicy {
	return safehttp.DialPolicy{Deny: p.Deny, ProtectedAddresses: p.Addresses}
}

func hostDialer(ctx context.Context, h HostInput, p Protection, r Resolver) (*safehttp.PolicyDialer, error) {
	policy := p.policy()
	if len(p.Deny) == 0 {
		return nil, unreachable()
	}
	policy.Ports = []uint16{h.Port}
	if h.AllowPrivate {
		as, err := resolve(ctx, r, h.Host)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			a = a.Unmap()
			if a.IsLoopback() {
				policy.AllowLoopback = append(policy.AllowLoopback, a)
			} else if a.IsPrivate() {
				policy.AllowPrivate = append(policy.AllowPrivate, a)
			}
		}
	}
	d, err := safehttp.NewDialer(policy)
	if err != nil {
		return nil, unreachable()
	}
	return d, nil
}
