package logupload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Bounds of one request to the target of an integration (SPEC-0010 D59, D60).
const (
	Timeout          = 10 * time.Second
	MaxResponseBytes = 64 << 10
)

// maxAddresses bounds the addresses of a private target.
const maxAddresses = 64

// Protection returns the protected tuples of the panel (wildcard ports
// included) and its own addresses, taken anew for every request.
type Protection func(ctx context.Context) (deny []netip.AddrPort, own []netip.Addr, err error)

// still asks whether a request may go out after all, right before the client
// connects, and keeps the refusal.
type still struct {
	ask     func(context.Context) error
	refusal atomic.Pointer[error]
}

type stillKey struct{}

func (s *still) check(ctx context.Context) error {
	if s.ask == nil {
		return nil
	}
	err := s.ask(ctx)
	if err != nil {
		s.refusal.Store(&err)
	}
	return err
}

// askingResolver asks after the lookup, which can take seconds: the dialer
// connects next.
type askingResolver struct{ next safehttp.Resolver }

func (r askingResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	addresses, err := r.next.LookupNetIP(ctx, network, host)
	if s, ok := ctx.Value(stillKey{}).(*still); ok && err == nil {
		err = s.check(ctx)
	}
	if err != nil {
		return nil, err
	}
	return addresses, nil
}

// Client posts to the address an operator entered for an integration (SPEC-0010
// D56 OI-4, D60): https only, no redirects, Timeout for everything and at most
// MaxResponseBytes of the answer. It connects to public addresses only. The
// exception for a private target belongs to one Request: it admits the private
// and loopback addresses of that host on that port, never the panel's own
// listeners and database.
type Client struct {
	public     *safehttp.Client
	config     safehttp.PublicConfig
	protection Protection
}

// NewClient returns a client; cfg is the zero value outside of tests.
func NewClient(cfg safehttp.PublicConfig, protection Protection) (*Client, error) {
	if protection == nil {
		return nil, errors.New("logupload: protection required")
	}
	cfg.MaxRedirects = 0
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	cfg.Resolver = askingResolver{cfg.Resolver}
	public, err := safehttp.NewPublic(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{public: public, config: cfg, protection: protection}, nil
}

// Request is one POST.
type Request struct {
	URL string
	// AllowPrivate admits a target in a private network.
	AllowPrivate bool
	ContentType  string
	Body         []byte
	// Bearer is sent as the Authorization header; zero sends none.
	Bearer secret.Secret
	// Still is asked right before the connection is opened, after the lookup of
	// a name; Post returns its error and nothing leaves. A switch that is turned
	// off later than that, while the client connects and writes (at most
	// Timeout), does not stop the request. With AllowPrivate the dialer looks the
	// name up once more in between.
	Still func(ctx context.Context) error
}

// Answer is what came back. Without an answer Status is 0.
type Answer struct {
	Status int
	Body   []byte
	// Sent reports that at least a part of the body may have left the panel.
	Sent bool
}

// Post sends r once. A status other than 2xx is not an error; a refused
// redirect is one with its status.
func (c *Client) Post(ctx context.Context, r Request) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var sent atomic.Bool
	may := &still{ask: r.Still}
	ctx = context.WithValue(ctx, stillKey{}, may)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return Answer{}, errors.New("logupload: invalid target address") // the error names the address
	}
	req.Header.Set("Content-Type", r.ContentType)
	req.Header.Set("User-Agent", "Halvo")
	if !r.Bearer.IsZero() {
		req.Header.Set("Authorization", "Bearer "+r.Bearer.Reveal())
	}
	do := c.public.Unary().Do
	if r.AllowPrivate {
		private, err := c.private(ctx, req.URL)
		if err != nil {
			if refusal := may.refusal.Load(); refusal != nil {
				return Answer{}, *refusal
			}
			return Answer{}, err
		}
		defer private.CloseIdleConnections()
		do = private.Do
	}
	if err := may.check(ctx); err != nil { // an address, or a connection that is open
		return Answer{}, err
	}
	res, err := do(req)
	if err != nil {
		if refusal := may.refusal.Load(); refusal != nil {
			return Answer{}, *refusal
		}
		answer := Answer{Sent: sent.Load()}
		if res != nil { // a redirect, whose body is closed; it can be here before the trace
			answer.Status, answer.Sent = res.StatusCode, true
		}
		return answer, err
	}
	defer func() { _ = res.Body.Close() }()
	answer := Answer{Status: res.StatusCode, Sent: true}
	if answer.Body, err = io.ReadAll(io.LimitReader(res.Body, MaxResponseBytes+1)); err != nil {
		return answer, fmt.Errorf("logupload: read answer: %w", err)
	}
	if len(answer.Body) > MaxResponseBytes {
		return answer, fmt.Errorf("logupload: %w", safehttp.ErrResponseTooLarge)
	}
	return answer, nil
}

// private is the client of one request to a target that may be private.
func (c *Client) private(ctx context.Context, target *url.URL) (*http.Client, error) {
	port := uint64(443)
	if p := target.Port(); p != "" {
		var err error
		if port, err = strconv.ParseUint(p, 10, 16); err != nil || port == 0 {
			return nil, errors.New("logupload: invalid target port")
		}
	}
	deny, own, err := c.protection(ctx)
	if err != nil || len(deny) == 0 {
		return nil, errors.Join(errors.New("logupload: the panel's own addresses are not known"), err)
	}
	policy := safehttp.DialPolicy{Ports: []uint16{uint16(port)}, Deny: deny}
	if slices.ContainsFunc(deny, func(a netip.AddrPort) bool { return a.Addr().IsUnspecified() }) {
		policy.ProtectedAddresses = own
	}
	addresses, err := c.resolve(ctx, target.Hostname())
	if err != nil {
		return nil, err
	}
	for _, a := range addresses {
		switch a = a.Unmap(); {
		case a.IsLoopback():
			policy.AllowLoopback = append(policy.AllowLoopback, a)
		case a.IsPrivate():
			policy.AllowPrivate = append(policy.AllowPrivate, a)
		}
	}
	return safehttp.NewPolicyClient(policy, safehttp.PolicyClientOptions{RootCAs: c.config.RootCAs, Timeout: Timeout, MaxResponseBytes: MaxResponseBytes + 1})
}

func (c *Client) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	addresses, err := c.config.Resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 || len(addresses) > maxAddresses {
		return nil, errors.New("logupload: the target does not resolve")
	}
	return addresses, nil
}
