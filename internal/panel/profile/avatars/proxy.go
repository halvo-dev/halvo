package avatars

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Limits of the outside services (SPEC-0009 D102).
const (
	// FetchTimeout bounds one fetch with its redirects; decoding comes on top.
	FetchTimeout = 5 * time.Second
	// WaitTimeout bounds the wait for one of the maxFetches connections. The
	// request that waits still gets its picture before its own deadline of 30 s.
	WaitTimeout = 20 * time.Second
	// MaxFetchBytes bounds the picture of a service.
	MaxFetchBytes = 256 << 10
	// MaxRedirects are followed on the same host only.
	MaxRedirects = 2
	// maxFetches run at the same time: a long list of users must not open a
	// connection for each of them.
	maxFetches = 8

	// CacheEntries and CacheBytes bound the pictures kept in memory.
	CacheEntries = 2048
	CacheBytes   = 32 << 20
	// A picture is kept for a day. That there is none, or none the panel can
	// use, for an hour. A failure for a minute: a service that is down neither
	// delays every page nor hides the pictures for long once it is back. That
	// the panel itself was too busy says nothing about a picture and is not kept.
	PictureTTL = 24 * time.Hour
	MissingTTL = time.Hour
	FailureTTL = time.Minute
)

// proxy fetches the pictures of the outside services and keeps them for a
// while. Its content is a cache: a restart loses nothing.
type proxy struct {
	client  *safehttp.Client
	decode  func(context.Context, []byte) (icon.Icon, error) // icon.Service.Reencode
	clock   clock.Clock
	logger  *slog.Logger
	slots   chan struct{}
	timeout time.Duration // FetchTimeout
	wait    time.Duration // WaitTimeout

	mu      sync.Mutex
	entries map[string]*list.Element // of *entry, by the address at the service
	recent  *list.List               // most recently used first
	bytes   int
	flights map[string]*flight
}

// entry is a kept answer; a picture without bytes is a kept 404 or failure.
type entry struct {
	raw     string
	picture icon.Icon
	expires time.Time
}

// flight is one running fetch that every request for the same picture awaits.
type flight struct {
	done    chan struct{}
	picture icon.Icon
}

func newProxy(cfg Config) (*proxy, error) {
	// The client follows no redirect itself: it cannot be told to stay on
	// the host (send).
	cfg.Public.MaxRedirects = 0
	client, err := safehttp.NewPublic(cfg.Public)
	if err != nil {
		return nil, fmt.Errorf("avatars: client: %w", err)
	}
	return &proxy{client: client, decode: cfg.Icons.Reencode, clock: cfg.Clock, logger: cfg.Logger, slots: make(chan struct{}, maxFetches), timeout: FetchTimeout, wait: WaitTimeout,
		entries: map[string]*list.Element{}, recent: list.New(), flights: map[string]*flight{}}, nil
}

// get returns the picture at raw, an address of service, or ErrNotFound.
func (p *proxy) get(ctx context.Context, service, raw string) (icon.Icon, error) {
	p.mu.Lock()
	i, ok := p.cached(raw)
	if ok {
		p.mu.Unlock()
		return found(i)
	}
	f, running := p.flights[raw]
	if !running {
		f = &flight{done: make(chan struct{})}
		p.flights[raw] = f
		// Others may wait for it, so it does not end with this request.
		go p.fly(context.WithoutCancel(ctx), service, raw, f)
	}
	p.mu.Unlock()
	select {
	case <-f.done:
		return found(f.picture)
	case <-ctx.Done():
		return icon.Icon{}, ctx.Err()
	}
}

func found(i icon.Icon) (icon.Icon, error) {
	if len(i.PNG) == 0 {
		return icon.Icon{}, ErrNotFound
	}
	return i, nil
}

// fly fetches the picture, keeps the answer and wakes everybody who waits.
func (p *proxy) fly(ctx context.Context, service, raw string, f *flight) {
	i, ttl, reason := p.fetch(ctx, raw)
	if reason != "" {
		// Neither the address nor the hash in it: it stands for a user.
		p.logger.InfoContext(ctx, "avatar fetch failed", "service", service, "reason", reason)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	f.picture = i
	delete(p.flights, raw)
	if ttl > 0 {
		p.keep(&entry{raw: raw, picture: i, expires: p.clock.Now().Add(ttl)})
	}
	close(f.done)
}

// tooMany is the reason of a fetch that never got its turn.
const tooMany = "too many fetches at once"

// fetch returns the picture at raw and how long the answer counts, not at all if
// the panel was too busy to get one. Without a picture, reason says why for the
// log; a plain 404 needs none.
func (p *proxy) fetch(ctx context.Context, raw string) (i icon.Icon, ttl time.Duration, reason string) {
	body, status, reason := p.body(ctx, raw)
	switch {
	case status == http.StatusNotFound:
		return icon.Icon{}, MissingTTL, ""
	case reason == tooMany:
		return icon.Icon{}, 0, reason
	case reason != "":
		return icon.Icon{}, FailureTTL, reason
	}
	i, err := p.decode(ctx, body)
	switch {
	case errors.Is(err, icon.ErrInvalid):
		return icon.Icon{}, MissingTTL, "unusable picture"
	case err != nil:
		return icon.Icon{}, 0, "no decoder was free"
	}
	return i, PictureTTL, ""
}

// body returns the bytes at raw, or the status or the reason without them.
func (p *proxy) body(ctx context.Context, raw string) (body []byte, status int, reason string) {
	turn := time.NewTimer(p.wait)
	defer turn.Stop()
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-turn.C:
		return nil, 0, tooMany
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	res, err := p.send(ctx, raw)
	if err != nil {
		return nil, 0, icon.Failure(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, res.StatusCode, fmt.Sprintf("status %d", res.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(res.Body, MaxFetchBytes+1))
	if err != nil || len(body) > MaxFetchBytes {
		return nil, res.StatusCode, "body unreadable or too large"
	}
	return body, res.StatusCode, ""
}

// send requests raw and follows up to MaxRedirects redirects on the same host:
// what the address says about a user goes to no other one.
func (p *proxy) send(ctx context.Context, raw string) (*http.Response, error) {
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "image/png, image/jpeg, image/gif, image/webp")
		res, err := p.client.Unary().Do(req)
		// A redirect comes back with its answer, whose body is closed.
		if res == nil || !errors.Is(err, safehttp.ErrRedirect) {
			return res, err
		}
		next, locErr := res.Location()
		if locErr != nil || hop == MaxRedirects || !sameHost(next, req.URL) {
			return nil, err
		}
		raw = next.String()
	}
}

func sameHost(next, u *url.URL) bool {
	return next.Scheme == "https" && next.Host == u.Host && next.User == nil
}

// cached returns the kept answer for raw. The caller holds mu.
func (p *proxy) cached(raw string) (icon.Icon, bool) {
	el, ok := p.entries[raw]
	if !ok {
		return icon.Icon{}, false
	}
	e := el.Value.(*entry) //nolint:forcetypeassert // the list holds nothing else
	if !p.clock.Now().Before(e.expires) {
		p.drop(el)
		return icon.Icon{}, false
	}
	p.recent.MoveToFront(el)
	return e.picture, true
}

// keep stores e and drops the least recently used entries over the bounds. The
// caller holds mu.
func (p *proxy) keep(e *entry) {
	if el, ok := p.entries[e.raw]; ok {
		p.drop(el)
	}
	p.entries[e.raw] = p.recent.PushFront(e)
	p.bytes += len(e.picture.PNG)
	for len(p.entries) > CacheEntries || p.bytes > CacheBytes {
		p.drop(p.recent.Back())
	}
}

func (p *proxy) drop(el *list.Element) {
	e := p.recent.Remove(el).(*entry) //nolint:forcetypeassert // the list holds nothing else
	delete(p.entries, e.raw)
	p.bytes -= len(e.picture.PNG)
}
