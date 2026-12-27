package platform

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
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
// safehttp.NewPublic(PublicConfig{MaxRedirects: 5, Dialer: d}).Stream(),
// where d is a safehttp PolicyDialer with pullDeny. So every hop passes the
// public-unicast guard and the deny tuples, TLS is verified, redirects stay
// https-only and are dialed again. The client is rebuilt when the
// protected tuples or the ports of the daemon change; Stream has no total timeout or body bound, the
// pull enforces --pull-timeout, the idle timeout and the size itself.
type publicPulls struct {
	own      func() []uint16
	settings func(context.Context) (*daemonv1.NodeSettings, error)

	mu   sync.Mutex
	key  string
	doer safehttp.Doer
}

func (p *publicPulls) client(ctx context.Context) (safehttp.Doer, error) {
	var settings *daemonv1.NodeSettings
	if p.settings != nil {
		s, err := p.settings(ctx)
		if err != nil {
			return safehttp.Doer{}, fmt.Errorf("%w: node settings: %w", fileops.ErrPullUnavailable, err)
		}
		settings = s
	}
	deny, err := pullDeny(p.own(), settings)
	if err != nil {
		return safehttp.Doer{}, err
	}
	parts := make([]string, len(deny))
	for i, d := range deny {
		parts[i] = d.String()
	}
	key := strings.Join(parts, ",")
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.key == key && p.key != "" {
		return p.doer, nil
	}
	d, err := safehttp.NewDialer(safehttp.DialPolicy{Deny: deny})
	if err != nil {
		return safehttp.Doer{}, fmt.Errorf("%w: pull dial policy: %w", fileops.ErrPullUnavailable, err)
	}
	c, err := safehttp.NewPublic(safehttp.PublicConfig{MaxRedirects: 5, Dialer: d})
	if err != nil {
		return safehttp.Doer{}, err
	}
	p.key, p.doer = key, c.Stream()
	return p.doer, nil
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
