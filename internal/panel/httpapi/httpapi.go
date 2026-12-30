// Package httpapi composes the panel's HTTP surface (01 §2): the REST API
// of contracts/openapi/panel.yaml through the generated router, NodeLink,
// and the embedded SPA, behind one middleware chain:
//
//  0. the client-IP resolver (SPEC-0010 D28, D39): the request's origin
//     from the socket peer and, behind a trusted proxy, the forwarding
//     headers, stored in the request context for every consumer;
//  1. security headers on every response (CSP without unsafe-inline,
//     connect-src and form-action 'self' plus the enrolled nodes' origins
//     (form-action for the File API download form), frame-ancestors
//     'none', nosniff, same-origin referrer, HSTS for an https public URL;
//     no CORS headers, AC-14);
//  2. http.CrossOriginProtection on every non-safe REST and SPA request,
//     login included (AC-13);
//  3. per route, from the generated operation table: the REST body limit
//     (login 8 KiB) and total deadline, then the session check for every
//     authenticated operation;
//  4. the per-request grant cache on every REST request (SPEC-0005 D20);
//  5. authorization in the handler via authz (404 before 403, P-PERM-04).
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"

	activityhttp "github.com/halvo/halvo/internal/panel/activity/http"
	adminhttp "github.com/halvo/halvo/internal/panel/admin/http"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	backupshttp "github.com/halvo/halvo/internal/panel/backups/http"
	databaseshttp "github.com/halvo/halvo/internal/panel/databases/http"
	eggshttp "github.com/halvo/halvo/internal/panel/eggs/http"
	infrahttp "github.com/halvo/halvo/internal/panel/infra/http"
	mailhttp "github.com/halvo/halvo/internal/panel/mail/http"
	"github.com/halvo/halvo/internal/panel/permcatalog"
	platformhttp "github.com/halvo/halvo/internal/panel/platform/http"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/slots"
	"github.com/halvo/halvo/internal/panel/profile"
	profilehttp "github.com/halvo/halvo/internal/panel/profile/http"
	scheduleshttp "github.com/halvo/halvo/internal/panel/schedules/http"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/panel/telemetry"
	webhookshttp "github.com/halvo/halvo/internal/panel/webhooks/http"
	"github.com/halvo/halvo/internal/panel/webui"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/connlimit"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// Origins lists the enrolled nodes' public URLs for connect-src.
type Origins interface {
	EnrolledOrigins(ctx context.Context) ([]string, error)
}

// Compat is the compatible API: Wrap puts its dispatcher in front of the
// native API, which gets every request without a compatible key unchanged
// (SPEC-0016 D1); Mount adds its paths outside of /api/, in front of the web
// interface.
type Compat interface {
	Wrap(native http.Handler) http.Handler
	Mount(mux *http.ServeMux, web http.Handler)
}

// Mounter installs extra routes (NodeLink) on the root mux.
type Mounter interface {
	Mount(mux *http.ServeMux)
}

// Config configures the handler.
type Config struct {
	Logger    *slog.Logger
	PublicURL *url.URL
	Version   string
	Auth      *authhttp.Handlers
	Infra     *infrahttp.Handlers
	Servers   *servershttp.Handlers
	Eggs      *eggshttp.Handlers
	Backups   *backupshttp.Handlers
	Schedules *scheduleshttp.Handlers
	Databases *databaseshttp.Handlers
	Activity  *activityhttp.Handlers
	Avatars   *profilehttp.Handlers
	Mail      *mailhttp.Handlers
	Webhooks  *webhookshttp.Handlers
	Origins   Origins
	NodeLink  Mounter
	// UI is the SPA file system; nil uses the embedded build.
	UI fs.FS
	// Locale is the document language of a page load (SPEC-0013 D16:
	// Accept-Language, then app.default_locale); nil keeps the build's.
	Locale func(r *http.Request) string
	// Admin serves the SPEC-0010 admin operations; nil uses the stubs.
	Admin *adminhttp.Handlers
	// Platform serves the SPEC-0012 update, setup, egg index and mail
	// status operations; nil uses the stubs (TASK-0111).
	Platform *platformhttp.Handlers
	// Uploads and Telemetry serve the SPEC-0010 D57 to D59 operations.
	Uploads   *logupload.Handlers
	Telemetry *telemetry.Handlers
	// Captcha returns the auth.captcha setting (SPEC-0009 D94: the CSP
	// allows Cloudflare Turnstile only while it is "turnstile"); nil is off.
	Captcha func(ctx context.Context) (string, error)
	// CSP is the snapshot of the CSP inputs (TASK-0228); nil builds one
	// over Origins and Captcha that only its refresh interval renews.
	CSP *CSPSource
	// SessionLimit counts one session request of userID (SPEC-0009 D19:
	// api.rate_limit.session per user and minute, never a global key,
	// S-09); nil limits nothing.
	SessionLimit func(ctx context.Context, userID string) (ok bool, retry time.Duration, err error)
	// ClientIP is the proxy configuration of the one client-IP resolver
	// (SPEC-0010 D28, D39; TASK-0092); nil trusts no proxy. The resolver
	// runs for every request before any handler (clientip.Middleware).
	ClientIP clientip.Config
	// Maintenance is the SPEC-0012 D13 gate (TASK-0114); nil is never in
	// maintenance.
	Maintenance MaintenanceGate
	// Compat is the API that is compatible with Pterodactyl and Pelican
	// (SPEC-0016, TASK-0527); nil: the native API only.
	Compat Compat
}

// MaintenanceGate is the self-update maintenance mode (SPEC-0012 D13,
// D39, D49(1)): Active reports the helper's marker; Bypass reports whether
// the request's session (never an API key) belongs to a user holding
// admin.updates.manage (root included).
type MaintenanceGate interface {
	Active() bool
	Bypass(r *http.Request) bool
}

// MaintenanceRetryAfter is the Retry-After of a maintenance answer.
const MaintenanceRetryAfter = 30 * time.Second

// maintenanceExempt are the route classes that stay up during maintenance
// (SPEC-0012 D49(1)): public (health, branding) and the session-establishing
// classes, so an admin can still sign in.
var maintenanceExempt = map[permissions.RouteClass]bool{
	permissions.ClassPublic: true, permissions.ClassPrimaryLogin: true, permissions.ClassMfaChallenge: true,
	permissions.ClassFirstFactorSetup: true, permissions.ClassAuthState: true, permissions.ClassLogout: true, permissions.ClassSudo: true,
}

// maintenance answers 503 maintenance with Retry-After while the gate is
// active, unless the request's session bypasses it (SPEC-0012 D49(1)). It
// runs after the session check, so the bypass sees the session.
func (t *routeTable) maintenance(next http.Handler) http.Handler {
	if t.gate == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t.gate.Active() && !t.gate.Bypass(r) {
			p := problem.New(apierrors.Maintenance, "The panel is being updated; try again shortly.")
			p.RetryAfter = MaintenanceRetryAfter
			problem.Write(w, r, t.logger, p)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Aliases give the embedded module handlers distinct field names.
type (
	activityOps  = activityhttp.Handlers
	avatarsOps   = profilehttp.Handlers
	mailOps      = mailhttp.Handlers
	webhooksOps  = webhookshttp.Handlers
	authOps      = authhttp.Handlers
	infraOps     = infrahttp.Handlers
	serversOps   = servershttp.Handlers
	eggsOps      = eggshttp.Handlers
	backupsOps   = backupshttp.Handlers
	schedulesOps = scheduleshttp.Handlers
	databasesOps = databaseshttp.Handlers
	adminOps     = adminhttp.Handlers
	platformOps  = platformhttp.Handlers
	permOps      = permcatalog.Handlers
	uploadOps    = logupload.Handlers
	telemetryOps = telemetry.Handlers
)

// operations implements openapi.ServerInterface by embedding the module
// handlers; a missing operation is a compile error.
type operations struct {
	*activityOps
	*avatarsOps
	*mailOps
	*webhooksOps
	*authOps
	*infraOps
	*serversOps
	*eggsOps
	*backupsOps
	*schedulesOps
	*databasesOps
	*adminOps
	*platformOps
	*permOps
	*uploadOps
	*telemetryOps
	// SPEC-0015 D36–D41 contract stubs (TASK-0450, spec0015_wow_stubs.go).
	version string
}

var _ openapi.ServerInterface = (*operations)(nil)

// GetHealth implements GET /api/client/health (TASK-0003 wire format).
func (o *operations) GetHealth(w http.ResponseWriter, _ *http.Request) {
	jsonbody.Write(w, http.StatusOK, openapi.Health{Status: "ok", Version: o.version})
}

// New returns the panel's root handler.
func New(cfg Config) (http.Handler, error) {
	if cfg.Auth == nil || cfg.Infra == nil || cfg.Servers == nil || cfg.Eggs == nil || cfg.Uploads == nil || cfg.Telemetry == nil || cfg.Origins == nil || cfg.PublicURL == nil || cfg.Avatars == nil {
		return nil, errors.New("httpapi: missing dependency")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.UI == nil {
		cfg.UI = webui.FS()
	}
	if cfg.Backups == nil {
		cfg.Backups = backupshttp.New(cfg.Logger)
	}
	if cfg.Schedules == nil {
		cfg.Schedules = scheduleshttp.New(cfg.Logger)
	}
	if cfg.Databases == nil {
		cfg.Databases = databaseshttp.New(cfg.Logger)
	}
	if cfg.Activity == nil {
		cfg.Activity = activityhttp.New(cfg.Logger)
	}
	if cfg.Mail == nil {
		cfg.Mail = mailhttp.New(cfg.Logger)
	}
	if cfg.Webhooks == nil {
		cfg.Webhooks = webhookshttp.New(cfg.Logger)
	}
	if cfg.Admin == nil {
		cfg.Admin = adminhttp.New(cfg.Logger)
	}
	if cfg.Platform == nil {
		cfg.Platform = platformhttp.New(cfg.Logger)
	}
	ops := &operations{activityOps: cfg.Activity, avatarsOps: cfg.Avatars, mailOps: cfg.Mail, webhooksOps: cfg.Webhooks, authOps: cfg.Auth, infraOps: cfg.Infra, serversOps: cfg.Servers, eggsOps: cfg.Eggs, backupsOps: cfg.Backups, schedulesOps: cfg.Schedules, databasesOps: cfg.Databases, adminOps: cfg.Admin, platformOps: cfg.Platform, permOps: permcatalog.New(), uploadOps: cfg.Uploads, telemetryOps: cfg.Telemetry, version: cfg.Version}

	api := http.NewServeMux()
	table, err := newRouteTable(api, cfg.Auth, cfg.SessionLimit, cfg.Logger)
	if err != nil {
		return nil, err
	}
	table.gate = cfg.Maintenance
	openapi.HandlerWithOptions(ops, openapi.StdHTTPServerOptions{
		BaseRouter: table,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			// SPEC-0009 D13, D34 (TASK-0083 Results): the OAuth callback
			// validates its query in the auth service, so a malformed or
			// repeated parameter is a failure like any other: the neutral
			// 302 after the floor, never the router's 422.
			if r.Pattern == oauthCallbackPattern {
				ops.OauthCallback(w, r, r.PathValue("idp_id"), openapi.OauthCallbackParams{})
				return
			}
			// Malformed path, query or header parameters.
			problem.Write(w, r, cfg.Logger, problem.Validation(problem.Field("", apierrors.ValidationFailed)))
		},
	})
	if missing := table.unregistered(); len(missing) > 0 {
		return nil, fmt.Errorf("httpapi: operations without a route: %v", missing)
	}
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		problem.Write(w, r, cfg.Logger, problem.New(apierrors.NotFound, "No such API route."))
	})

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		problem.Write(w, r, cfg.Logger, problem.New(apierrors.CrossOriginRejected, "Cross-origin request rejected."))
	}))

	root := http.NewServeMux()
	if cfg.NodeLink != nil {
		cfg.NodeLink.Mount(root)
	}
	native, web := cop.Handler(api), cop.Handler(webui.LocalizedHandler(cfg.UI, cfg.Locale))
	if cfg.Compat != nil {
		cfg.Compat.Mount(root, web)
		root.Handle("/api/", cfg.Compat.Wrap(native))
	} else {
		root.Handle("/api/", native)
	}
	// SPEC-0010 D11, D17: the generated table's public routes outside /api/
	// (health probes, branding images) are exact paths through the same chain.
	for _, path := range rootPaths() {
		root.Handle(path, native)
	}
	root.Handle("/", web)
	// SPEC-0010 D28, D39 (TASK-0092): every consumer below reads the
	// resolved origin from the request context (authhttp.ClientIP); a
	// request whose forwarding headers the resolver refuses is 400.
	csp := cfg.CSP
	if csp == nil {
		csp = NewCSPSource(cfg.Origins, cfg.Captcha, nil, cfg.Logger)
	}
	refuse := func(w http.ResponseWriter, r *http.Request) {
		problem.Write(w, r, cfg.Logger, problem.New(apierrors.BadRequest, "The forwarding headers of the request are invalid."))
	}
	return securityHeaders(clientip.Middleware(cfg.ClientIP, refuse, root), csp, cfg.PublicURL.Scheme == "https"), nil
}

// oauthCallbackPattern is the ServeMux pattern of the OAuth callback.
const oauthCallbackPattern = http.MethodGet + " /api/client/auth/oauth/{idp_id}/callback"

// rootPaths returns the generated table's paths outside /api/, once each.
func rootPaths() []string {
	var paths []string
	for _, r := range permissions.Rules() {
		if !strings.HasPrefix(r.Path, "/api/") && !slices.Contains(paths, r.Path) {
			paths = append(paths, r.Path)
		}
	}
	return paths
}

// routeTable is the generated router's ServeMux: it wraps every operation
// with the middleware its row of the generated operation table demands, and
// refuses routes the table does not know (fail closed).
type routeTable struct {
	mux          *http.ServeMux
	auth         *authhttp.Handlers
	sessionLimit func(ctx context.Context, userID string) (bool, time.Duration, error)
	logger       *slog.Logger
	rules        map[string]permissions.Rule
	seen         map[string]bool
	err          error
	// gate is the SPEC-0012 maintenance mode (TASK-0114).
	gate MaintenanceGate
	// bodies are the places of the large JSON bodies.
	bodies *jsonbody.Places
}

func newRouteTable(mux *http.ServeMux, auth *authhttp.Handlers, limit func(context.Context, string) (bool, time.Duration, error), logger *slog.Logger) (*routeTable, error) {
	t := &routeTable{mux: mux, auth: auth, sessionLimit: limit, logger: logger, rules: map[string]permissions.Rule{}, seen: map[string]bool{}, bodies: jsonbody.NewPlaces()}
	for _, r := range permissions.Rules() {
		key := r.Method + " " + r.Path
		if prev, ok := t.rules[key]; ok && prev.Authenticated != r.Authenticated {
			return nil, fmt.Errorf("httpapi: inconsistent rules for %s", key)
		}
		t.rules[key] = r
	}
	return t, nil
}

// HandleFunc implements openapi.ServeMux.
func (t *routeTable) HandleFunc(pattern string, fn func(http.ResponseWriter, *http.Request)) {
	rule, ok := t.rules[pattern]
	if !ok {
		t.err = errors.Join(t.err, fmt.Errorf("httpapi: route %q is not in the operation table", pattern))
		return
	}
	t.seen[pattern] = true
	limit := BodyLimit(rule.OperationID)
	h := GrantCache(http.HandlerFunc(fn))
	if limit > slots.FreeBody {
		h = t.placed(h, limit)
	}
	// SPEC-0012 D13, D49(1) (TASK-0114): every classed operation outside
	// the exempt classes is gated; after the session check.
	if class, ok := permissions.OperationClass(rule.OperationID); ok && !maintenanceExempt[class] {
		h = t.maintenance(h)
	}
	if rule.Authenticated {
		h = t.auth.RequireSession(t.limitSession(keepConnection(h)))
	}
	if class, _ := permissions.OperationClass(rule.OperationID); class == permissions.ClassSetupSession {
		h = t.refuseSetupKeys(h)
	}
	limits := httpserver.RouteLimits{MaxBodyBytes: limit, Deadline: Deadline(rule.OperationID)}
	t.mux.Handle(pattern, httpserver.REST(limits)(h))
}

// placed lets the handler of a route take a place for a large JSON body. It
// counts for the user, with all sessions and keys (S-09). A route without a
// session never gets here: its limit is SessionlessBodyLimit at most.
func (t *routeTable) placed(next http.Handler, limit int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, done := t.bodies.For(r, authz.SubjectFrom(r.Context()).UserID, limit)
		defer done()
		next.ServeHTTP(w, r)
	})
}

// refuseSetupKeys is the setup_session row of the access matrix for API keys
// (SPEC-0012 D45(9), SPEC-0009 D38): the setup routes have no session
// requirement, so RequireSession never sees them; a request with a Bearer
// Authorization header (any value whose scheme starts with "Bearer" in any
// case, as the auth routes detect it) answers 403 api_key_not_allowed before
// the handler, without reading the key.
func (t *routeTable) refuseSetupKeys(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, v := range r.Header.Values("Authorization") {
			if v = strings.TrimLeft(v, " \t"); len(v) >= 6 && strings.EqualFold(v[:6], "Bearer") {
				problem.Write(w, r, t.logger, auth.ErrKeyNotAllowed)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// limitSession applies api.rate_limit.session (SPEC-0009 D19) to a request
// that RequireSession admitted with a session: one count per request in
// the user's bucket, 429 rate_limited with Retry-After beyond it. API-key
// requests have the per-key limits of the auth service instead.
func (t *routeTable) limitSession(next http.Handler) http.Handler {
	if t.sessionLimit == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, key := auth.APIKeyFrom(r.Context()); !key {
			if sess, ok := auth.SessionFrom(r.Context()); ok && sess.User.ID != "" {
				allowed, retry, err := t.sessionLimit(r.Context(), sess.User.ID)
				if err != nil {
					problem.Write(w, r, t.logger, fmt.Errorf("httpapi: session rate limit: %w", err))
					return
				}
				if !allowed {
					problem.Write(w, r, t.logger, problem.RateLimited(retry))
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// keepConnection tells the listener whose request RequireSession admitted, by
// session or by key: its connection stays until the request ends (TASK-0738).
// The body has not been read yet.
func keepConnection(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !connlimit.KeepForUser(r.Context(), authz.SubjectFrom(r.Context()).UserID) {
			panic(http.ErrAbortHandler) // the connection is closed: change nothing
		}
		next.ServeHTTP(w, r)
	})
}

// Per-route body limits of SPEC-0002 § Limits; every other route has the
// 64 KiB default and login 8 KiB.
const (
	// SessionlessBodyLimit is the one of every other operation without a
	// session. Such a body never takes a place of the panel, so nobody without
	// an account can use them up (S-09). The largest valid one, a passkey
	// login, has less than 14 KiB.
	SessionlessBodyLimit = slots.FreeBody
	EggBodyLimit         = 1 << 20 // egg create and update
	ImportBodyLimit      = 4 << 20 // egg import (content ≤ 2 MiB, JSON-escaped; TASK-0510)
	ConfirmBodyLimit     = 1 << 20 // import confirm (an edited definition ≤ 512 KiB, D55)
	// DatabaseHostBodyLimit fits a 64 KiB CA PEM (JSON-escaped) plus the
	// other host fields (SPEC-0007 DatabaseHostCreate/Update).
	DatabaseHostBodyLimit = 256 << 10
	// IdentityProviderBodyLimit fits a 64 KiB CA PEM (JSON-escaped) plus the
	// other provider fields (SPEC-0009 IdentityProviderCreate/Update, D78).
	IdentityProviderBodyLimit = 256 << 10
	// BrandingBodyLimit is the largest branding image, the 512 KiB logo
	// (SPEC-0010 D17, D32); the handler bounds the favicon to 64 KiB.
	BrandingBodyLimit = 512 << 10
)

// SetupStepDeadline is the route deadline of updateSetupStep (SPEC-0012
// D20(3), TASK-0116 F2): the instance step's ACME order has its own
// 3-minute budget inside the step's 4-minute bound (setup.StepTimeout).
const SetupStepDeadline = 5 * time.Minute

// Deadline returns the request deadline of an operation; 0 is the REST
// default (httpserver.DefaultDeadline).
func Deadline(operationID string) time.Duration {
	if operationID == "updateSetupStep" {
		return SetupStepDeadline
	}
	return 0
}

// BodyLimit returns the request body limit of an operation.
func BodyLimit(operationID string) int64 {
	switch operationID {
	case "login":
		return httpserver.LoginBodyLimit
	case "createEgg", "updateEgg":
		return EggBodyLimit
	case "createEggImport":
		return ImportBodyLimit
	case "confirmEggImport":
		return ConfirmBodyLimit
	case "createDatabaseHost", "updateDatabaseHost":
		return DatabaseHostBodyLimit
	case "createIdentityProvider", "updateIdentityProvider":
		return IdentityProviderBodyLimit
	case "uploadBrandingAsset":
		return BrandingBodyLimit
	case "uploadAccountAvatar", "uploadEggIcon", "uploadServerIcon":
		return icon.MaxSourceBytes
	case "uploadAccountConsoleFont":
		return profile.ConsoleFontLimit
	}
	if rules := permissions.OperationRules(operationID); len(rules) > 0 && !rules[0].Authenticated {
		return SessionlessBodyLimit
	}
	return httpserver.DefaultBodyLimit
}

// GrantCache installs the per-request grant cache of SPEC-0005 D20: within
// one request authz reads each (subject, resource) grant set once; the
// cache dies with the request's context, so the next request reads fresh
// grants (D43).
func GrantCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(authz.WithGrantCache(r.Context())))
	})
}

// ServeHTTP implements openapi.ServeMux.
func (t *routeTable) ServeHTTP(w http.ResponseWriter, r *http.Request) { t.mux.ServeHTTP(w, r) }

func (t *routeTable) unregistered() []string {
	var out []string
	for k := range t.rules {
		if !t.seen[k] {
			out = append(out, k)
		}
	}
	if t.err != nil {
		out = append(out, t.err.Error())
	}
	sort.Strings(out)
	return out
}

var safeOrigin = regexp.MustCompile(`^https?://[A-Za-z0-9.\-\[\]:]+$`)

// TurnstileOrigin serves the Cloudflare Turnstile script and frame
// (SPEC-0009 D15, D94).
const TurnstileOrigin = "https://challenges.cloudflare.com"

// Sources of reCAPTCHA v2 (SPEC-0009 D101): the one script the SPA adds, the
// releases that script loads the rest from, and the frame of the widget.
// Google's FAQ (developers.google.com/recaptcha/docs/faq, read 2026-12-28)
// allows scripts from everything below /recaptcha/ on both hosts; the panel
// names only the two paths in use, so that no other script there can run in
// its pages. The FAQ also lists recaptcha.google.com for frames and
// www.google.com for connect-src; they stay out, because the token arrives
// without them.
const (
	RecaptchaScript   = "https://www.google.com/recaptcha/api.js"
	RecaptchaReleases = "https://www.gstatic.com/recaptcha/releases/"
	RecaptchaFrame    = "https://www.google.com/recaptcha/"
)

// ContentSecurityPolicy returns the CSP for the given enrolled node URLs:
// connect-src gets each node origin and its WebSocket origin (console, File
// API), form-action each node origin (the File API download form posts to
// <base_url>/download, SPEC-0003 D8, § 3.4).
func ContentSecurityPolicy(nodeURLs []string) string {
	return ContentSecurityPolicyWith(nodeURLs, "")
}

// ContentSecurityPolicyWith is ContentSecurityPolicy with the sources of the
// captcha kind (the value of auth.captcha, SPEC-0009 D94, D101): turnstile
// allows TurnstileOrigin, recaptcha the sources of Google and the Trusted
// Types policies its script needs. Every other value adds nothing: no page
// reaches Cloudflare or Google while its kind is not selected (D59).
func ContentSecurityPolicyWith(nodeURLs []string, captcha string) string {
	connect := []string{"'self'"}
	forms := []string{"'self'"}
	seen := map[string]bool{}
	for _, u := range nodeURLs {
		if !safeOrigin.MatchString(u) || seen[u] {
			continue
		}
		seen[u] = true
		ws := "wss://" + strings.TrimPrefix(u, "https://")
		if strings.HasPrefix(u, "http://") {
			ws = "ws://" + strings.TrimPrefix(u, "http://")
		}
		connect = append(connect, u, ws)
		forms = append(forms, u)
	}
	script, frame, types := "script-src 'self'; ", "", trustedTypes
	switch captcha {
	case "turnstile":
		script = "script-src 'self' " + TurnstileOrigin + "; "
		frame = "frame-src 'self' " + TurnstileOrigin + "; "
	case "recaptcha":
		script = "script-src 'self' " + RecaptchaScript + " " + RecaptchaReleases + "; "
		frame = "frame-src 'self' " + RecaptchaFrame + "; "
		types = recaptchaTrustedTypes
	}
	return "default-src 'self'; " + script + "style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src " + strings.Join(connect, " ") + "; " + frame +
		"frame-ancestors 'none'; base-uri 'none'; form-action " + strings.Join(forms, " ") + "; " +
		types + "object-src 'none'"
}

// trustedTypes enforces Trusted Types (05 §Security, audit WEB-07): the
// browser refuses plain strings at the DOM XSS sinks (innerHTML, script
// URLs, eval), and the only policy that may create the values is the SPA's
// "halvo" (web/app/src/lib/trusted-types.ts), which accepts nothing but the
// script URLs it knows. A second policy of that name is refused, so an
// injected script cannot obtain one.
const trustedTypes = "require-trusted-types-for 'script'; trusted-types halvo; "

// recaptchaTrustedTypes is trustedTypes while auth.captcha is recaptcha.
// Google's script creates its own policy goog#html and assigns the address of
// its second script as a plain string, which only a policy named default can
// turn into a trusted value. The SPA defines that policy before it loads the
// script and lets it accept nothing but that address (TASK-0601).
const recaptchaTrustedTypes = "require-trusted-types-for 'script'; trusted-types halvo default goog#html; "

// PermissionsPolicy turns off powerful browser features the panel never
// uses, for the page and every frame in it (audit WEB-18). WebAuthn keeps
// its default (allowed for the panel's own origin).
const PermissionsPolicy = "camera=(), microphone=(), geolocation=(), usb=(), serial=(), hid=(), " +
	"payment=(), display-capture=()"

func securityHeaders(next http.Handler, csp *CSPSource, hsts bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A captcha widget loads only in the SPA document, so only
		// responses outside /api/ (and NodeLink) may allow it; API
		// responses keep the stricter base policy.
		document := !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/halvo.daemon.")
		h := w.Header()
		h.Set("Content-Security-Policy", csp.Policy(r.Context(), document))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", PermissionsPolicy)
		if hsts {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
