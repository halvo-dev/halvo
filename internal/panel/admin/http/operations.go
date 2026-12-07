// The SPEC-0010 health, log and dashboard handlers (TASK-0093; D10–D14,
// D24, D31, D34, D35, D46–D50, D52, D55). They replace the TASK-0093
// stubs; the decisions are the services': health.Service (checks, probe,
// token), logs.Files (files, pages, bounds) and dashboard.Service
// (widgets). The handlers check the operation's permission through authz
// and record the admin events of panel/admin.

package http

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin/dashboard"
	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
)

// Request limits of D10, D11.
const (
	// RefreshLimitClass is the per-actor refresh limit (1 per minute,
	// never a global key, S-09; TASK-0090 F4).
	RefreshLimitClass = "health.refresh"
	// ProbeLimitClass is the per-IP limit of GET /health.
	ProbeLimitClass = "health.probe"
	// ProbeLimit is the number of probe requests per minute and client IP.
	ProbeLimit = 60
)

// Services are the TASK-0093 services of the handlers.
type Services struct {
	Pool      *pgxpool.Pool
	Clock     clock.Clock
	Authz     *authz.Authorizer
	Recorder  genactivity.Recorder
	Health    *health.Service
	Dashboard *dashboard.Service
	// Logs is the log directory; nil (no files could be opened) lists no
	// day and answers logs_not_found for every date.
	Logs *logs.Files
	// LogRetention reads logs.retention_days.
	LogRetention func(ctx context.Context) (int, error)
	// LiveLimit overrides ProbeLimit for GET /health/live (negative: no
	// limit; test panels, whose manual clock never ends a minute).
	LiveLimit int
}

// operations holds the wiring of one Handlers.
type operations struct {
	Services
	refresh *ratelimit.Limiter
	probe   *ratelimit.Limiter
	live    *liveLimiter
}

// opServices holds the TASK-0093 services of each Handlers (WithServices).
// The Handlers struct is TASK-0092's file (spec0010_stubs.go), so this
// wiring lives beside it, keyed weakly by the handler and dropped with it,
// as WithRoles does.
var opServices sync.Map // weak.Pointer[Handlers] → *operations

// liveLimits holds the in-process limiter of GET /health/live per Handlers
// (it never touches the database, D11), also without WithServices.
var liveLimits sync.Map // weak.Pointer[Handlers] → *liveLimiter

// WithServices wires the health, log and dashboard services into h and
// returns h (app.go). Without it these operations answer 501
// not_implemented, as the stubs did, except GET /health/live.
func WithServices(h *Handlers, s Services) (*Handlers, error) {
	if s.Clock == nil {
		s.Clock = clock.System{}
	}
	ops := &operations{Services: s}
	var err error
	if ops.refresh, err = ratelimit.New(s.Pool, s.Clock, RefreshLimitClass, 1, time.Minute); err != nil {
		return nil, err
	}
	if ops.probe, err = ratelimit.New(s.Pool, s.Clock, ProbeLimitClass, ProbeLimit, time.Minute); err != nil {
		return nil, err
	}
	ops.live = h.liveLimiter(s.Clock)
	if s.LiveLimit != 0 {
		ops.live.setLimit(s.LiveLimit)
	}
	k := weak.Make(h)
	opServices.Store(k, ops)
	runtime.AddCleanup(h, func(k weak.Pointer[Handlers]) { opServices.Delete(k) }, k)
	return h, nil
}

// ops returns the wired services, or answers 501 and returns nil.
func (h *Handlers) ops(w http.ResponseWriter, r *http.Request) *operations {
	if v, ok := opServices.Load(weak.Make(h)); ok {
		if o, _ := v.(*operations); o != nil {
			return o
		}
	}
	h.spec0010Unavailable(w, r)
	return nil
}

func (h *Handlers) liveLimiter(clk clock.Clock) *liveLimiter {
	k := weak.Make(h)
	if v, ok := liveLimits.Load(k); ok {
		return v.(*liveLimiter) //nolint:forcetypeassert // only liveLimiters are stored
	}
	l := &liveLimiter{clock: clk, limit: ProbeLimit, window: time.Minute}
	if v, loaded := liveLimits.LoadOrStore(k, l); loaded {
		return v.(*liveLimiter) //nolint:forcetypeassert // only liveLimiters are stored
	}
	runtime.AddCleanup(h, func(k weak.Pointer[Handlers]) { liveLimits.Delete(k) }, k)
	return l
}

// check answers 403 unless subj holds p unrestricted (every operation of
// this file is node-independent, D4).
func (h *Handlers) check(w http.ResponseWriter, r *http.Request, o *operations, p permissions.Permission) bool {
	err := o.Authz.CheckAdminNode(r.Context(), authz.SubjectFrom(r.Context()), p, "")
	if err == nil {
		return true
	}
	if errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrOtherNode) {
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	problem.Write(w, r, h.logger, err)
	return false
}

// record records an admin event of the caller in its own transaction.
func (o *operations) record(ctx context.Context, name genactivity.Name, props map[string]any, also func(pgx.Tx) error) error {
	return db.InTx(ctx, o.Pool, func(tx pgx.Tx) error {
		if also != nil {
			if err := also(tx); err != nil {
				return err
			}
		}
		if o.Recorder == nil {
			return nil
		}
		return o.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, authz.SubjectFrom(ctx)), name, props))
	})
}

// actorKey is the per-actor limit key: the API key, else the user.
func actorKey(s authz.Subject) string {
	if s.Key != nil {
		return "key:" + s.Key.ID()
	}
	return "user:" + s.UserID
}

func reportJSON(rep health.Report) openapi.HealthReport {
	out := openapi.HealthReport{Status: openapi.HealthCheckStatus(rep.Status), Stale: rep.Stale, FailedCount: rep.FailedCount,
		WarningCount: rep.WarningCount, Checks: make([]openapi.HealthCheck, 0, len(rep.Checks))}
	if rep.RefreshedAt != nil {
		t := rep.RefreshedAt.UTC()
		out.RefreshedAt = &t
	}
	for _, c := range rep.Checks {
		details := make([]openapi.HealthCheckDetail, 0, len(c.Details))
		for _, d := range c.Details {
			details = append(details, openapi.HealthCheckDetail{Name: d.Name, Value: d.Value})
		}
		out.Checks = append(out.Checks, openapi.HealthCheck{Id: openapi.HealthCheckID(c.ID), Status: openapi.HealthCheckStatus(c.Status),
			MessageKey: c.MessageKey, Details: details, CheckedAt: c.CheckedAt.UTC()})
	}
	return out
}

// GetAdminHealth implements GET /api/application/health (admin.health.read).
func (h *Handlers) GetAdminHealth(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminHealthRead) {
		return
	}
	rep, err := o.Health.Report(r.Context())
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, reportJSON(rep))
}

// RefreshAdminHealth implements POST /api/application/health/refresh
// (admin.health.read; 1 per minute per actor, coalesced; D10, F4).
func (h *Handlers) RefreshAdminHealth(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminHealthRead) {
		return
	}
	ok, retry, err := o.refresh.Allow(r.Context(), actorKey(authz.SubjectFrom(r.Context())))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if !ok {
		problem.Write(w, r, h.logger, problem.RateLimited(retry))
		return
	}
	rep, err := o.Health.Refresh(r.Context())
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := o.record(r.Context(), genactivity.AdminHealthRefresh, nil, nil); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, reportJSON(rep))
}

// RotateHealthToken implements POST /api/application/health/token
// (admin.settings.manage; auth_trust: a human root in sudo, D35, D49).
func (h *Handlers) RotateHealthToken(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminSettingsManage) {
		return
	}
	now := o.Clock.Now().UTC().Truncate(time.Second)
	var tok openapi.HealthTokenCreated
	err := o.record(r.Context(), genactivity.AdminHealthTokenRotate, nil, func(tx pgx.Tx) error {
		created, err := health.RotateTokenTx(r.Context(), tx, now)
		if err != nil {
			return err
		}
		shown := created.Reveal() // the one response that shows it (D35)
		tok = openapi.HealthTokenCreated{Token: &shown, CreatedAt: now}
		return nil
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusCreated, tok)
}

// GetHealthProbe implements GET /health (D11, D35, D52): 404 without the
// token, else 200 ok or 503 failing|stale with the failed check IDs.
func (h *Handlers) GetHealthProbe(w http.ResponseWriter, r *http.Request, params openapi.GetHealthProbeParams) {
	o := h.ops(w, r)
	if o == nil {
		return
	}
	ok, retry, err := o.probe.Allow(r.Context(), clientKey(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if !ok {
		problem.Write(w, r, h.logger, problem.RateLimited(retry))
		return
	}
	status, failed, err := o.Health.Probe(r.Context(), params.XHalvoHealthToken)
	if errors.Is(err, health.ErrNoToken) {
		problem.Write(w, r, h.logger, problem.New(apierrors.NotFound, "Not found."))
		return
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	out := openapi.HealthProbe{Status: openapi.HealthProbeStatus(status)}
	code := http.StatusOK
	if status != health.ProbeOK {
		code = http.StatusServiceUnavailable
		ids := make([]openapi.HealthCheckID, 0, len(failed))
		for _, id := range failed {
			ids = append(ids, openapi.HealthCheckID(id))
		}
		out.Failed = &ids
	}
	jsonbody.Write(w, code, out)
}

// GetHealthLive implements GET /health/live (D11): 200 while the process
// serves, without the database; 60 per minute per client IP in process.
func (h *Handlers) GetHealthLive(w http.ResponseWriter, r *http.Request) {
	l := h.liveLimiter(clock.System{})
	if ok, retry := l.allow(clientKey(r)); !ok {
		problem.Write(w, r, h.logger, problem.RateLimited(retry))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.HealthLive{Status: openapi.HealthLiveOk})
}

// clientKey is the request's client IP (the one resolver, SPEC-0010 D28).
func clientKey(r *http.Request) string {
	ip := authhttp.ClientIP(r)
	if !ip.IsValid() {
		ip = netip.IPv6Unspecified()
	}
	return "ip:" + ip.String()
}

// liveLimiter is a fixed-window limit per client IP in process memory: the
// liveness probe never touches the database (D11). At most liveMaxKeys
// addresses are counted per window; beyond that the probe is allowed
// (liveness must not fail closed under an address spray).
type liveLimiter struct {
	clock  clock.Clock
	limit  int
	window time.Duration

	mu     sync.Mutex
	start  time.Time
	counts map[string]int
}

const liveMaxKeys = 65536

func (l *liveLimiter) setLimit(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = n
}

func (l *liveLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.limit < 0 {
		return true, 0
	}
	now := l.clock.Now()
	start := now.Truncate(l.window)
	if !start.Equal(l.start) || l.counts == nil {
		l.start, l.counts = start, map[string]int{}
	}
	n, seen := l.counts[key]
	if !seen && len(l.counts) >= liveMaxKeys {
		return true, 0
	}
	l.counts[key] = n + 1
	if n+1 > l.limit {
		return false, start.Add(l.window).Sub(now)
	}
	return true, 0
}
