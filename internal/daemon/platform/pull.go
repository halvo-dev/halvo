package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// dockerPorts are the Docker API ports a pull never reaches (D76).
var dockerPorts = []uint16{2375, 2376}

// pullDeny is the deny list of pulls (SPEC-0014 D76, SPEC-0007 D65): the
// wildcard addresses on the daemon's own ports (data path, SFTP) and the
// Docker API ports, plus NodeSettings.protected_tuples. An empty or
// unspecified address is a wildcard on its port and an IPv4-mapped address
// is unmapped; a tuple that is still not usable (no port, a zone, an
// unparsable address) fails the policy with fileops.ErrPullUnavailable
// instead of leaving its port out (fail closed, review L2).
func pullDeny(own []uint16, settings *daemonv1.NodeSettings) ([]netip.AddrPort, error) {
	ports := append(slices.Clone(own), dockerPorts...)
	var deny []netip.AddrPort
	wildcard := func(port uint16) {
		deny = append(deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port), netip.AddrPortFrom(netip.IPv6Unspecified(), port))
	}
	for _, p := range ports {
		wildcard(p)
	}
	for _, t := range settings.GetProtectedTuples() {
		port := t.GetPort()
		if port == 0 || port > 65535 {
			return nil, fmt.Errorf("%w: protected tuple without a valid port", fileops.ErrPullUnavailable)
		}
		if t.GetAddress() == "" {
			wildcard(uint16(port))
			continue
		}
		a, err := netip.ParseAddr(t.GetAddress())
		if err != nil || a.Zone() != "" {
			return nil, fmt.Errorf("%w: unusable protected tuple address", fileops.ErrPullUnavailable)
		}
		a = a.Unmap()
		if a.IsUnspecified() {
			wildcard(uint16(port))
			continue
		}
		deny = append(deny, netip.AddrPortFrom(a, uint16(port)))
	}
	slices.SortFunc(deny, func(a, b netip.AddrPort) int { return a.Compare(b) })
	return slices.Compact(deny), nil
}

// publicPulls is the production pull client (D76):
// safehttp.NewPublicPull(PublicConfig{Dialer: d}), where d is a safehttp
// PolicyDialer with pullDeny. So every hop passes the public-unicast guard and
// the deny tuples, TLS is verified, redirects stay https-only and are dialed
// again. The client is rebuilt when the protected tuples, the ports of the
// daemon or the redirect limit change; it has no total timeout or body
// bound, the pull enforces --pull-timeout, the idle timeout and the size
// itself.
//
// With a private allowlist or plain http (D78) the client is
// safehttp.NewPullClient, made anew for each pull, because it needs the
// addresses of the panel at that moment. It asks for the Docker networks again
// before every hop.
type publicPulls struct {
	own      func() []uint16
	settings func(context.Context) (*daemonv1.NodeSettings, error)
	// rules are the settings in force; nil is the public client with its
	// default.
	rules func(*daemonv1.NodeSettings) pullRules
	// subnets are those of every Docker network, panel the addresses of the
	// panel. Without an answer no private target is reached.
	subnets func(context.Context) ([]netip.Prefix, error)
	panel   func(context.Context) ([]netip.Addr, error)
	// resolver and dialer replace the ones of safehttp in tests.
	resolver safehttp.Resolver
	dialer   safehttp.Dialer

	mu   sync.Mutex
	key  string
	doer safehttp.Doer
}

// dockerNetworks lists the subnets of every Docker network but one.
type dockerNetworks interface {
	Subnets(ctx context.Context, except string) ([]netip.Prefix, error)
}

// newPulls returns the pulls of a node with the settings in force. No Docker
// network is left out of those that a pull never reaches.
func newPulls(remote *remoteSettings, settings func(context.Context) (*daemonv1.NodeSettings, error), networks dockerNetworks, panelHost string) *publicPulls {
	return &publicPulls{own: remote.ownPorts, settings: settings, rules: remote.pullRules, panel: resolvePanel(panelHost),
		subnets: func(ctx context.Context) ([]netip.Prefix, error) { return networks.Subnets(ctx, "") }}
}

// current returns the node settings with the rules in force.
func (p *publicPulls) current(ctx context.Context) (*daemonv1.NodeSettings, pullRules, error) {
	rules := pullRules{redirects: safehttp.DefaultPullRedirects}
	if p.settings == nil {
		return nil, rules, nil
	}
	settings, err := p.settings(ctx)
	if err != nil {
		return nil, rules, fmt.Errorf("%w: node settings: %w", fileops.ErrPullUnavailable, err)
	}
	if p.rules != nil {
		rules = p.rules(settings)
	}
	return settings, rules, nil
}

// PlainHTTP reports whether a pull may start with an http URL.
func (p *publicPulls) PlainHTTP(ctx context.Context) bool {
	_, rules, err := p.current(ctx)
	return err == nil && rules.plain != safehttp.PlainHTTPOff
}

func (p *publicPulls) client(ctx context.Context) (safehttp.Doer, error) {
	settings, rules, err := p.current(ctx)
	if err != nil {
		return safehttp.Doer{}, err
	}
	deny, err := pullDeny(p.own(), settings)
	if err != nil {
		return safehttp.Doer{}, err
	}
	if len(rules.allow) > 0 || rules.plain != safehttp.PlainHTTPOff {
		return p.private(ctx, rules, deny)
	}
	parts := make([]string, len(deny))
	for i, d := range deny {
		parts[i] = d.String()
	}
	key := strings.Join(append(parts, "redirects "+strconv.Itoa(rules.redirects)), ",")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.key == key {
		return p.doer, nil
	}
	d, err := safehttp.NewDialer(safehttp.DialPolicy{Deny: deny})
	if err != nil {
		return safehttp.Doer{}, fmt.Errorf("%w: pull dial policy: %w", fileops.ErrPullUnavailable, err)
	}
	c, err := safehttp.NewPublicPull(safehttp.PublicConfig{MaxRedirects: rules.redirects, Dialer: d})
	if err != nil {
		return safehttp.Doer{}, err
	}
	p.key, p.doer = key, c
	return p.doer, nil
}

// private returns the client of one pull with the rules of D78.
func (p *publicPulls) private(ctx context.Context, rules pullRules, deny []netip.AddrPort) (safehttp.Doer, error) {
	if p.subnets == nil || p.panel == nil {
		return safehttp.Doer{}, fmt.Errorf("%w: the addresses of the node are unknown", fileops.ErrPullUnavailable)
	}
	panel, err := p.panel(ctx)
	if err == nil && len(panel) == 0 {
		err = errors.New("no address")
	}
	if err != nil {
		return safehttp.Doer{}, fmt.Errorf("%w: address of the panel: %w", fileops.ErrPullUnavailable, err)
	}
	c, err := safehttp.NewPullClient(safehttp.PullPolicy{Allow: rules.allow, PlainHTTP: rules.plain, MaxRedirects: rules.redirects,
		Deny: deny, Networks: p.networksNow, Protected: panel, Resolver: p.resolver, Dialer: p.dialer})
	if err != nil {
		return safehttp.Doer{}, fmt.Errorf("%w: pull dial policy: %w", fileops.ErrPullUnavailable, err)
	}
	return c, nil
}

// networksNow returns the subnets of the Docker networks for one connection.
func (p *publicPulls) networksNow(ctx context.Context) ([]netip.Prefix, error) {
	subnets, err := p.subnets(ctx)
	if err == nil && slices.ContainsFunc(subnets, func(n netip.Prefix) bool { return !n.IsValid() }) {
		err = errors.New("invalid subnet")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: Docker networks: %w", fileops.ErrPullUnavailable, err)
	}
	return subnets, nil
}

// Do sends one pull request.
func (p *publicPulls) Do(req *http.Request) (*http.Response, error) {
	c, err := p.client(req.Context())
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

// pullProgress is the console's pull_progress message of a pull (no URL).
func pullProgress(op *store.FileOperation) ws.ServerPullProgress {
	m := ws.ServerPullProgress{OperationId: op.ID, State: ws.ServerPullProgressState(op.State), ReceivedBytes: max(op.ProcessedBytes, 0), TotalBytes: max(op.TotalBytes, -1)}
	if op.State == store.OpFailed || op.State == store.OpCanceled || op.State == store.OpCleaning {
		m.ErrorType = op.ErrorType
	}
	return m
}
