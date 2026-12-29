package httpapi

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// CSPRefresh is the age after which a request reloads the CSP snapshot,
// so writes outside this process (the CLI) apply within it; node identity
// and settings commits of this process invalidate it at once.
const CSPRefresh = 5 * time.Second

// CSPReloadTimeout bounds one snapshot reload. It does not inherit the
// request's cancellation, and no request waits longer for the database.
const CSPReloadTimeout = time.Second

// CSPSource is the published snapshot of the CSP inputs (TASK-0228,
// PANEL-06): the enrolled nodes' origins and the captcha kind. Requests read the snapshot; only a missing, invalidated or
// stale one is reloaded, by one request at a time within CSPReloadTimeout.
// A failed reload keeps the last good inputs (none: the base policy) until
// the next refresh, so a stalled database never holds every response.
type CSPSource struct {
	origins Origins
	captcha func(context.Context) (string, error)
	now     func() time.Time
	logger  *slog.Logger
	snap    atomic.Pointer[cspSnapshot]
	reload  sync.Mutex
	// gen counts invalidations: a reload that started before one never
	// stores its (possibly older) result.
	gen atomic.Uint64
}

type cspSnapshot struct {
	urls []string
	// captcha is the value of auth.captcha, "" when it is not known.
	captcha  string
	loadedAt time.Time
}

// NewCSPSource returns the snapshot over origins and captcha (nil: off);
// nil now is the wall clock, nil logger slog.Default.
func NewCSPSource(origins Origins, captcha func(context.Context) (string, error), now func() time.Time, logger *slog.Logger) *CSPSource {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &CSPSource{origins: origins, captcha: captcha, now: now, logger: logger}
}

// Invalidate drops the snapshot; the next request reloads it.
func (c *CSPSource) Invalidate() {
	c.gen.Add(1)
	c.snap.Store(nil)
}

// Policy is the Content-Security-Policy of a response; document is false
// for API and NodeLink responses, which never allow a captcha service.
func (c *CSPSource) Policy(ctx context.Context, document bool) string {
	s := c.current(ctx)
	if !document {
		s.captcha = ""
	}
	return ContentSecurityPolicyWith(s.urls, s.captcha)
}

func (c *CSPSource) current(ctx context.Context) cspSnapshot {
	cur := c.snap.Load()
	if cur != nil && c.now().Sub(cur.loadedAt) < CSPRefresh {
		return *cur
	}
	if !c.reload.TryLock() {
		if cur != nil {
			return *cur // another request reloads
		}
		c.reload.Lock() // no snapshot yet: wait for the reload in progress
	}
	defer c.reload.Unlock()
	if now := c.snap.Load(); now != nil && now != cur && c.now().Sub(now.loadedAt) < CSPRefresh {
		return *now
	}
	gen := c.gen.Load()
	next := c.load(ctx, cur)
	if c.gen.Load() == gen {
		c.snap.Store(&next)
	}
	return next
}

// load reads both inputs; an input that fails keeps its value of prev
// (nil prev: no node origins, no captcha service — the fail-closed base policy).
func (c *CSPSource) load(ctx context.Context, prev *cspSnapshot) cspSnapshot {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CSPReloadTimeout)
	defer cancel()
	next := cspSnapshot{loadedAt: c.now()}
	if prev != nil {
		next.urls, next.captcha = prev.urls, prev.captcha
	}
	if c.origins != nil {
		urls, err := c.origins.EnrolledOrigins(ctx)
		if err != nil {
			c.logger.WarnContext(ctx, "CSP node origins unavailable; the last known ones stay (none: connect-src is 'self' only)", "error", err.Error())
		} else {
			next.urls = slices.Clone(urls)
		}
	}
	if c.captcha != nil {
		kind, err := c.captcha(ctx)
		if err != nil {
			// Fail closed: without the setting the CSP allows no
			// third-party script.
			c.logger.WarnContext(ctx, "CSP captcha setting unavailable; no captcha service is allowed", "error", err.Error())
			next.captcha = ""
		} else {
			next.captcha = kind
		}
	}
	return next
}
