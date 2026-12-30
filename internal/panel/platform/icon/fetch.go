package icon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Limits of a fetch (contract: fetchServerIcon).
const (
	FetchTimeout = 5 * time.Second
	MaxRedirects = 3
	// FetchLimit is the number of fetches per caller and FetchWindow,
	// server and egg icons together.
	FetchLimit  = 10
	FetchWindow = 10 * time.Minute
	// UploadLimit is the number of uploads per caller and UploadWindow,
	// server and egg icons together: one user cannot keep the decode slots
	// of the whole panel busy.
	UploadLimit  = 30
	UploadWindow = 10 * time.Minute
	MinURLBytes  = 9
	MaxURLBytes  = 2048
)

// errFetch answers every refused or failed fetch. It says nothing about the
// target, so a caller cannot use the panel to look around its network.
var errFetch = problem.New(apierrors.IconFetchFailed, "The image could not be fetched from the URL.")

// Config configures Service.
type Config struct {
	Pool   db.DBTX
	Clock  clock.Clock
	Logger *slog.Logger
	// Public configures the public client; MaxRedirects is set here.
	Public safehttp.PublicConfig
	// OwnAddresses returns the addresses of the panel and of every node; no
	// fetch may reach them, on any port. An error refuses the fetch.
	OwnAddresses func(ctx context.Context) ([]netip.Addr, error)
	// Uploads reads the uploaded pictures, those of the branding, too.
	Uploads *upload.Reader
}

// Service processes pictures and fetches them from https URLs. The eggs and
// the servers module share one, so its limits hold for both together.
type Service struct {
	cfg       Config
	processor *Processor
	fetches   *ratelimit.Limiter
	uploads   *ratelimit.Limiter
	timeout   time.Duration
}

// New returns the service.
func New(cfg Config) (*Service, error) {
	if cfg.Pool == nil || cfg.Clock == nil || cfg.OwnAddresses == nil || cfg.Uploads == nil {
		return nil, errors.New("icon: missing dependency")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.Public.MaxRedirects = MaxRedirects
	fetches, err := ratelimit.New(cfg.Pool, cfg.Clock, "icon-fetch", FetchLimit, FetchWindow)
	if err != nil {
		return nil, err
	}
	uploads, err := ratelimit.New(cfg.Pool, cfg.Clock, "icon-upload", UploadLimit, UploadWindow)
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, processor: NewProcessor(cfg.Logger), fetches: fetches, uploads: uploads, timeout: FetchTimeout}, nil
}

// allow counts one hit of userID (S-09).
func allow(ctx context.Context, l *ratelimit.Limiter, userID string) error {
	ok, retry, err := l.Allow(ctx, userID)
	if err == nil && !ok {
		err = problem.RateLimited(retry)
	}
	return err
}

// Upload counts one upload of userID and processes the picture b. It runs
// outside any transaction.
func (s *Service) Upload(ctx context.Context, userID string, b []byte) (Icon, error) {
	if s == nil {
		return Icon{}, errNotWired
	}
	if err := allow(ctx, s.uploads, userID); err != nil {
		return Icon{}, err
	}
	return s.process(ctx, b)
}

// Reencode processes a picture the panel fetched on its own, without a limit
// per caller: the avatar of a service the admin turned on (SPEC-0009 D102). It
// shares the decode slots of the panel. It runs outside any transaction.
func (s *Service) Reencode(ctx context.Context, b []byte) (Icon, error) {
	if s == nil {
		return Icon{}, errNotWired
	}
	return s.process(ctx, b)
}

// process is Processor.Process with the current time as UpdatedAt, in the
// precision the database keeps: every answer names the same instant.
func (s *Service) process(ctx context.Context, b []byte) (Icon, error) {
	i, err := s.processor.Process(ctx, b)
	i.UpdatedAt = s.cfg.Clock.Now().UTC().Truncate(time.Microsecond)
	return i, err
}

// Fetch counts one fetch of userID (S-09), gets the picture at raw and
// processes it. It runs outside any transaction. The URL is never logged or
// part of an error: it can carry a token.
func (s *Service) Fetch(ctx context.Context, userID, raw string) (Icon, error) {
	if s == nil {
		return Icon{}, errNotWired
	}
	if err := allow(ctx, s.fetches, userID); err != nil {
		return Icon{}, err
	}
	body, reason := s.get(ctx, raw)
	if reason != "" {
		if err := ctx.Err(); err != nil {
			return Icon{}, err
		}
		s.cfg.Logger.InfoContext(ctx, "icon fetch failed", "reason", reason)
		return Icon{}, errFetch
	}
	return s.process(ctx, body)
}

// errOwnAddress refuses an address of the panel or a node.
var errOwnAddress = errors.New("icon: an address of the panel or a node")

// Failure names why a request got no answer, for the log only. It never
// quotes err: that holds the URL.
func Failure(err error) string {
	var timeout net.Error
	if _, dns := errors.AsType[*net.DNSError](err); dns {
		return "DNS lookup"
	}
	_, certificate := errors.AsType[*tls.CertificateVerificationError](err)
	_, record := errors.AsType[tls.RecordHeaderError](err)
	switch {
	case errors.Is(err, safehttp.ErrBlockedAddress), errors.Is(err, errOwnAddress):
		return "address not allowed"
	case errors.Is(err, safehttp.ErrRedirect):
		return "redirect not followed"
	case certificate, record:
		return "TLS"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	}
	return "connection"
}

// get returns the body at raw, or why there is none, without any part of
// the URL.
func (s *Service) get(ctx context.Context, raw string) (body []byte, reason string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, "unusable URL"
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	own, err := s.cfg.OwnAddresses(ctx)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "icon fetch: the panel's and nodes' addresses are unknown", "error", err)
		return nil, "own addresses unknown"
	}
	// One client per fetch: it holds this fetch's view of the refused
	// addresses, and no connection outlives it.
	cfg := s.cfg.Public
	cfg.Dialer = ownDialer{next: cfg.Dialer, own: addressSet(own)}
	client, err := safehttp.NewPublic(cfg)
	if err != nil {
		return nil, "client"
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "unusable URL"
	}
	req.Header.Set("Accept", "image/png, image/jpeg, image/gif, image/webp")
	// Without it, net/http sends the whole URL as the referrer of a redirect.
	req.Header.Set("Referer", "https://"+u.Host+"/")
	res, err := client.Unary().Do(req)
	if err != nil {
		return nil, Failure(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Sprintf("status %d", res.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(res.Body, MaxSourceBytes+1))
	if err != nil || len(body) > MaxSourceBytes {
		return nil, "body unreadable or too large"
	}
	return body, ""
}

func addressSet(list []netip.Addr) map[netip.Addr]bool {
	set := make(map[netip.Addr]bool, len(list))
	for _, a := range list {
		set[a.Unmap().WithZone("")] = true
	}
	return set
}

// ownDialer refuses the panel's and the nodes' own addresses. safehttp calls
// it for every hop with the address it has checked and will connect to, so a
// name that changes its answer cannot pass it.
type ownDialer struct {
	next safehttp.Dialer
	own  map[netip.Addr]bool
}

func (d ownDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, fmt.Errorf("icon: dial: %w", err)
	}
	if d.own[ap.Addr().Unmap().WithZone("")] {
		return nil, errOwnAddress
	}
	if d.next == nil {
		return (&net.Dialer{Timeout: safehttp.DialTimeout}).DialContext(ctx, network, address)
	}
	return d.next.DialContext(ctx, network, address)
}
