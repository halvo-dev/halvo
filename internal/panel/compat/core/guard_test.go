package core_test

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

func newWorld(t testing.TB) (*front, *world, *core.Config) {
	t.Helper()
	w := coretest.NewWorld()
	f := &front{native: &native{}, settings: w.Settings, logs: paneltest.NewLogs()}
	w.Config.Logger = f.logs.Logger()
	api, err := core.New(w.Config)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = api.Wrap(f.native)
	return f, w, &w.Config
}

// requestOf is a request on a route with values that the world knows and the
// parameters that the route requires.
func requestOf(route compat.Route) (method, path, key string) {
	path = strings.ReplaceAll(route.Path, "{server}", "mine")
	key = "ptla_"
	if strings.HasPrefix(route.Path, "/api/client") {
		key = "ptlc_"
	}
	if !route.Dialects.Has(compat.Pterodactyl) {
		key = map[string]string{"ptla_": "papp_", "ptlc_": "pacc_"}[key]
	}
	path = param.ReplaceAllString(path, "7")
	query := url.Values{}
	for _, p := range route.Parameters {
		if !p.InPath && p.Required != 0 {
			query.Set(p.Name, "1")
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return route.Method, path, key + keyChars
}

// Every mapped route is refused for each of its permissions that the key
// lacks, whatever else it holds, and answered with exactly these permissions.
// The routes whose permission depends on the request are refused without all
// of them.
//
// Task: TASK-0527 AC-02 (S-01)
func TestAttackRoutePermissions(t *testing.T) {
	f, w, _ := newWorld(t)
	checked, open := 0, []string{}
	for _, route := range compat.Routes() {
		if route.Mapping == compat.NotApplicable {
			continue
		}
		method, path, key := requestOf(route)
		kind, scope := auth.KeyApplication, permissions.AdminScope
		if strings.HasPrefix(path, "/api/client") {
			kind, scope = auth.KeyAccount, permissions.ServerScope
		}
		status := func(scopes ...permissions.Permission) int {
			w.Hold(kind, scopes...)
			res, _ := f.do(t, method, path, bearer(key))
			if res.Code == http.StatusForbidden {
				if code, detail, halvo := errorOf(t, res); code != "AccessDeniedHttpException" || detail != "This action is unauthorized." || halvo != "forbidden" {
					t.Errorf("%s: %s", route.ID, res.Body)
				}
			}
			return res.Code
		}
		if route.ID == "C01" { // lists only the servers that pass the check
			if got := status(); got != http.StatusNotImplemented {
				t.Errorf("C01: %d", got)
			}
			continue
		}
		var conditional []permissions.Permission
		for _, c := range route.Conditional {
			conditional = append(conditional, c.Permission)
		}
		switch {
		case len(route.Permissions) > 0:
			for _, p := range route.Permissions {
				checked++
				if got := status(coretest.Without(scope, p)...); got != http.StatusForbidden {
					t.Errorf("%s without %s: %d", route.ID, p, got)
				}
			}
			if got := status(route.Permissions...); got != http.StatusNotImplemented {
				t.Errorf("%s with its permissions: %d", route.ID, got)
			}
		case len(conditional) > 0:
			checked++
			if got := status(coretest.Without(scope, conditional...)...); got != http.StatusForbidden {
				t.Errorf("%s without any of its permissions: %d", route.ID, got)
			}
			for _, p := range conditional {
				if got := status(p); got != http.StatusNotImplemented {
					t.Errorf("%s with %s: %d", route.ID, p, got)
				}
			}
		default:
			open = append(open, route.ID)
			if got := status(); got != http.StatusNotImplemented {
				t.Errorf("%s without a permission: %d", route.ID, got)
			}
		}
	}
	if want := []string{"C02", "C03", "C10"}; !slices.Equal(open, want) {
		t.Errorf("open to every key of the kind: %v, want %v", open, want)
	}
	if checked < 130 {
		t.Errorf("only %d permissions checked", checked)
	}
}

// Every route asks for a key of its own kind and never for the public class,
// which would admit both kinds: a key of the other kind is refused on every
// route, also on those that no key may use.
//
// Task: TASK-0527 AC-02 (D6)
func TestAttackKeyKindOfEveryRoute(t *testing.T) {
	f, w, _ := newWorld(t)
	for _, route := range compat.Routes() {
		method, path, key := requestOf(route)
		class, other, scope, text := permissions.ClassApplication, auth.KeyAccount, permissions.ServerScope, "This account does not have permission to access the API."
		if strings.HasPrefix(path, "/api/client") {
			class, other, scope = permissions.ClassClient, auth.KeyApplication, permissions.AdminScope
			text = "You are attempting to use an application API key on an endpoint that requires a client API key."
		}
		w.Asked = nil
		w.Hold(other, coretest.Without(scope)...)
		res, _ := f.do(t, method, path, bearer(key))
		if len(w.Asked) != 1 || w.Asked[0].Class != class {
			t.Errorf("%s asked for %+v, want one key of the class %s", route.ID, w.Asked, class)
			continue
		}
		if _, detail, _ := errorOf(t, res); res.Code != http.StatusForbidden || detail != text {
			t.Errorf("%s with a key of the other kind: %d %s", route.ID, res.Code, res.Body)
		}
	}
}

// Every route answers in each of its dialects, behind the dispatcher and with
// a key of the prefix: the handler of exactly this route gets the call, or the
// route refuses it, and the native API never sees it.
//
// AC: SPEC-0016 AC-17
func TestEveryRouteAnswersItsKeys(t *testing.T) {
	f, w, cfg := newWorld(t)
	type answer struct {
		route   string
		dialect compat.Dialect
	}
	var got []answer
	for id, pending := range cfg.Handlers {
		cfg.Handlers[id] = func(ctx context.Context, call *core.Call) (core.Reply, error) {
			got = append(got, answer{call.Route.ID, call.Dialect})
			return pending(ctx, call)
		}
	}
	api, err := core.New(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = api.Wrap(f.native)
	answers := map[compat.Dialect]int{}
	for key, dialect := range compatKeys {
		client := strings.HasPrefix(key, "ptlc_") || strings.HasPrefix(key, "pacc_")
		kind := auth.KeyApplication
		if client {
			kind = auth.KeyAccount
		}
		w.Hold(kind, permissions.All()...)
		for _, route := range compat.Routes() {
			if !route.Dialects.Has(dialect) || strings.HasPrefix(route.Path, "/api/client") != client {
				continue
			}
			answers[dialect]++
			got = nil
			method, path, _ := requestOf(route)
			res, wentNative := f.do(t, method, path, bearer(key))
			if wentNative {
				t.Errorf("%s: %s with %s reached the native API", dialect, route.ID, key[:5])
				continue
			}
			_, _, halvo := errorOf(t, res)
			if route.Mapping == compat.NotApplicable {
				if len(got) != 0 || halvo != string(route.Refusal) {
					t.Errorf("%s: %s with %s: %v, %d %s", dialect, route.ID, key[:5], got, res.Code, res.Body)
				}
			} else if want := []answer{{route.ID, dialect}}; !slices.Equal(got, want) {
				t.Errorf("%s: %s with %s: answered by %v, %d %s", dialect, route.ID, key[:5], got, res.Code, res.Body)
			}
		}
	}
	for _, dialect := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		want := 0
		for _, route := range compat.Routes() {
			if route.Dialects.Has(dialect) {
				want++
			}
		}
		if answers[dialect] != want || want < 100 {
			t.Errorf("%s: %d of %d routes asked", dialect, answers[dialect], want)
		}
	}
}

// A permission that no check would see does not start.
//
// Task: TASK-0527 AC-02 (S-01)
func TestRefusesUncheckedPermissions(t *testing.T) {
	client := []permissions.Permission{permissions.ServerFilesRead}
	admin := []permissions.Permission{permissions.AdminUsersRead}
	for name, route := range map[string]compat.Route{
		"server permission without a server":   {ID: "C99", Path: "/api/client/things", Permissions: client},
		"admin permission on the client API":   {ID: "C99", Path: "/api/client/servers/{server}/x", Permissions: admin},
		"server permission for an application": {ID: "A99", Path: "/api/application/servers/{server}", Permissions: client},
		"unknown permission":                   {ID: "A99", Path: "/api/application/x", Permissions: []permissions.Permission{"admin.x"}},
		"conditional permission":               {ID: "C99", Path: "/api/client/x", Conditional: []compat.ConditionalPermission{{Permission: client[0]}}},
	} {
		if err := core.Checkable(&route); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// The states of a server in which the other panels answer only its details,
// with their texts, and one answer for a server that does not exist and one
// that the key may not see.
//
// Task: TASK-0527 AC-02 (T-A07)
func TestServerOfARoute(t *testing.T) {
	f, w, _ := newWorld(t)
	ready := w.Server
	pending, now := "pending", time.Now()
	states := map[string]struct {
		change func(*servers.Server)
		detail string
	}{
		"suspended":      {func(s *servers.Server) { s.SuspendedAt, s.InstallState = &now, "failed" }, "This server is currently suspended and the functionality requested is unavailable."},
		"maintenance":    {func(s *servers.Server) { s.NodeMaintenance, s.Transferring = true, true }, "The node of this server is currently under maintenance and the functionality requested is unavailable."},
		"installing":     {func(s *servers.Server) { s.InstallState = servers.InstallRunning }, "This server has not yet completed its installation process, please try again later."},
		"install failed": {func(s *servers.Server) { s.InstallState = servers.InstallFailed }, "This server has not yet completed its installation process, please try again later."},
		"restoring":      {func(s *servers.Server) { s.RestoreState = &pending }, "This server is currently restoring from a backup, please try again later."},
		"transferring":   {func(s *servers.Server) { s.Transferring = true }, "This server is currently being transferred to a new machine, please try again later."},
	}
	w.Hold(auth.KeyAccount, permissions.All()...)
	routes := 0
	for _, route := range compat.Routes() {
		if !strings.HasPrefix(route.Path, "/api/client/servers/{server}") {
			continue
		}
		routes++
		method, path, key := requestOf(route)
		for name, state := range states {
			w.Server = ready
			state.change(&w.Server)
			res, _ := f.do(t, method, path, bearer(key))
			if route.ID == "C18" {
				if res.Code != http.StatusNotImplemented {
					t.Errorf("C18 %s: %d %s", name, res.Code, res.Body)
				}
				continue
			}
			if code, detail, _ := errorOf(t, res); res.Code != http.StatusConflict || code != "ServerStateConflictException" || detail != state.detail {
				t.Errorf("%s %s: %d %s", route.ID, name, res.Code, res.Body)
			}
		}
		// A failed restore stays stored until the next one. The native service
		// decides what the server can do until then, also that next restore.
		w.Server = ready
		w.Server.RestoreState = new("failed")
		if res, _ := f.do(t, method, path, bearer(key)); res.Code == http.StatusConflict {
			t.Errorf("%s after a failed restore: %d %s", route.ID, res.Code, res.Body)
		}
		w.Server = ready
		var bodies []string
		for _, reference := range []string{"unknown", "foreign"} {
			res, _ := f.do(t, method, strings.Replace(path, "/mine", "/"+reference, 1), bearer(key))
			if code, detail, _ := errorOf(t, res); res.Code != http.StatusNotFound || code != "NotFoundHttpException" || detail != "The requested resource does not exist on this server." {
				t.Errorf("%s %s: %d %s", route.ID, reference, res.Code, res.Body)
			}
			bodies = append(bodies, res.Body.String())
		}
		if bodies[0] != bodies[1] {
			t.Errorf("%s tells a foreign server from an unknown one: %s %s", route.ID, bodies[0], bodies[1])
		}
	}
	if routes < 50 {
		t.Fatalf("only %d routes of a server", routes)
	}
}

// Failed keys count per address, or per /64 with IPv6; beyond the limit they
// get 429. A key that works is never refused for its address, and what fails
// for another reason does not count (S-09).
//
// Task: TASK-0527 AC-02 (D9)
func TestAttackFailedKeysPerAddress(t *testing.T) {
	f, w, _ := newWorld(t)
	good, malformed := bearer("ptla_"+keyChars), bearer("ptla_x")
	w.Hold(auth.KeyApplication, permissions.AdminUsersRead)
	from := func(address string, header http.Header) int {
		t.Helper()
		f.remote = address
		res, _ := f.do(t, http.MethodGet, "/api/application/users", header)
		if res.Code == http.StatusTooManyRequests {
			if code, detail, _ := errorOf(t, res); code != "ThrottleRequestsException" || detail != "Too Many Attempts." || res.Header().Get("Retry-After") != "20" || res.Header().Get("X-RateLimit-Limit") != "" {
				t.Errorf("%v %s", res.Header(), res.Body)
			}
		}
		return res.Code
	}
	const a, b = "192.0.2.1:1", "192.0.2.2:1"
	w.KeyErr = auth.ErrKeyInvalid
	for i, want := range []int{401, 401} {
		if got := from(a, good); got != want {
			t.Errorf("unknown key %d: %d", i, got)
		}
	}
	for i, want := range []int{401, 429, 429} {
		if got := from(a, malformed); got != want {
			t.Errorf("malformed key %d: %d", i, got)
		}
	}
	if got := from(a, good); got != http.StatusTooManyRequests {
		t.Errorf("unknown key beyond the limit: %d", got)
	}
	if got := from(b, good); got != http.StatusUnauthorized {
		t.Errorf("another address: %d", got)
	}
	w.KeyErr = nil
	if got := from(a, good); got != http.StatusNotImplemented {
		t.Errorf("a key that works at a limited address: %d", got)
	}
	w.KeyErr = auth.ErrKeyInvalid
	for _, address := range []string{"[2001:db8::1]:1", "[2001:db8::2]:1", "[2001:db8:0:1::1]:1", "[::ffff:192.0.2.9]:1"} {
		from(address, good)
	}
	for subject, want := range map[string]int{"2001:db8::/64": 2, "2001:db8:0:1::/64": 1, "192.0.2.9": 1} {
		if w.Failures[subject] != want {
			t.Errorf("%s has %d failures, want %d (%v)", subject, w.Failures[subject], want, w.Failures)
		}
	}
	before := len(w.Failures)
	for _, err := range []error{auth.ErrKeyIPDenied, auth.ErrKeyNotAllowed, auth.ErrMfaRequired, auth.ErrAccountSuspended} {
		w.KeyErr = err
		from("198.51.100.7:1", good)
	}
	if len(w.Failures) != before {
		t.Errorf("another refusal counted as a failed key: %v", w.Failures)
	}
}

// The refusals of a key with the texts of the recordings, and the request that
// the native check gets.
//
// Task: TASK-0527 AC-02 (D6, D11)
func TestRefusalsOfAKey(t *testing.T) {
	f, w, _ := newWorld(t)
	f.remote = "192.0.2.30:4711"
	w.Hold(auth.KeyApplication, permissions.All()...)
	for name, tc := range map[string]struct {
		err          error
		path         string
		status       int
		code, detail string
		limit        string
	}{
		"address": {auth.ErrKeyIPDenied, "/api/client", 403, "AccessDeniedHttpException",
			"This IP address (192.0.2.30) does not have permission to access the API using these credentials.", ""},
		"second factor": {auth.ErrMfaRequired, "/api/client", 400, "TwoFactorAuthRequiredException",
			"Two-factor authentication is required on this account in order to access this endpoint.", ""},
		"suspended owner":         {auth.ErrAccountSuspended, "/api/client", 403, "AccessDeniedHttpException", "This action is unauthorized.", ""},
		"limit of a client":       {problem.RateLimited(20 * time.Second), "/api/client", 429, "ThrottleRequestsException", "Too Many Attempts.", "240"},
		"limit of an application": {problem.RateLimited(20 * time.Second), "/api/application/users", 429, "ThrottleRequestsException", "Too Many Attempts.", "600"},
		"application key on the client API": {nil, "/api/client", 403, "AccessDeniedHttpException",
			"You are attempting to use an application API key on an endpoint that requires a client API key.", ""},
	} {
		w.KeyErr = tc.err
		res, _ := f.do(t, http.MethodGet, tc.path, bearer("ptla_"+keyChars))
		code, detail, _ := errorOf(t, res)
		if res.Code != tc.status || code != tc.code || detail != tc.detail || res.Header().Get("X-RateLimit-Limit") != tc.limit ||
			(res.Header().Get("X-RateLimit-Remaining") == "0") != (tc.limit != "") || (res.Header().Get("Retry-After") != "") != (tc.limit != "") {
			t.Errorf("%s: %d %v %s", name, res.Code, res.Header(), res.Body)
		}
	}
	w.KeyErr = nil
	w.Hold(auth.KeyAccount)
	res, _ := f.do(t, http.MethodGet, "/api/application/users", bearer("ptlc_"+keyChars))
	if _, detail, _ := errorOf(t, res); res.Code != http.StatusForbidden || detail != "This account does not have permission to access the API." {
		t.Errorf("account key on the application API: %d %s", res.Code, res.Body)
	}
	for _, in := range w.Asked {
		if in.CreatorAllowed == nil || in.SessionOnly || in.Client.IP != netip.MustParseAddr("192.0.2.30") || in.Presented.IsZero() {
			t.Fatalf("the native check got %+v", in)
		}
	}
	if len(w.Failures) != 0 {
		t.Errorf("a refusal of a key that exists counted as a failed key: %v", w.Failures)
	}
	// A creator without admin.api_keys.manage ends the key; an error of the
	// grants is no answer about the creator.
	allowed := w.Asked[0].CreatorAllowed
	if ok, err := allowed(t.Context(), auth.User{ID: "usr_root", RootAdmin: true}); !ok || err != nil {
		t.Errorf("a root admin: %v %v", ok, err)
	}
	if ok, err := allowed(t.Context(), auth.User{ID: "usr_nobody"}); ok || err != nil {
		t.Errorf("a user without the permission: %v %v", ok, err)
	}
}

// The account routes that no key may use answer 403 to a key that works
// (D12), and everything waits while the panel updates itself.
//
// Task: TASK-0527 AC-02
func TestRefusedRoutesAndMaintenance(t *testing.T) {
	f, w, cfg := newWorld(t)
	refused := 0
	for _, route := range compat.Routes() {
		if route.Mapping != compat.NotApplicable {
			continue
		}
		method, path, key := requestOf(route)
		kind := auth.KeyApplication
		if strings.HasPrefix(path, "/api/client") {
			kind = auth.KeyAccount
			refused++
		}
		w.Hold(kind, permissions.All()...)
		res, _ := f.do(t, method, path, bearer(key))
		want := http.StatusForbidden
		if route.Refusal == apierrors.NotImplemented {
			want = http.StatusNotImplemented
		}
		if _, _, halvo := errorOf(t, res); res.Code != want || halvo != string(route.Refusal) {
			t.Errorf("%s: %d %s", route.ID, res.Code, res.Body)
		}
	}
	if refused != 13 {
		t.Errorf("%d refused account routes, want 13", refused)
	}
	cfg.Maintenance = func() bool { return true }
	api, err := core.New(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = api.Wrap(f.native)
	w.Hold(auth.KeyApplication, permissions.All()...)
	res, _ := f.do(t, http.MethodGet, "/api/application/users", bearer("ptla_"+keyChars))
	if _, _, halvo := errorOf(t, res); res.Code != http.StatusServiceUnavailable || halvo != "maintenance" || res.Header().Get("Retry-After") != "30" {
		t.Errorf("maintenance: %d %v %s", res.Code, res.Header(), res.Body)
	}
}

// The log of a request names the route, never the address it was called with,
// its query or its key (D10, S-13).
//
// Task: TASK-0527 AC-02
func TestRequestLog(t *testing.T) {
	f, w, _ := newWorld(t)
	f.remote = "192.0.2.30:4711"
	w.Hold(auth.KeyAccount, permissions.All()...)
	f.do(t, http.MethodGet, "/api/client/servers/mine/resources?token=secret-in-the-query", bearer("ptlc_"+keyChars))
	f.do(t, http.MethodGet, "/api/client/secret-in-the-path", bearer("ptlc_"+keyChars))
	logs := f.logs.String()
	for _, want := range []string{"compat request", "GET /api/client/servers/{server}/resources", "501", "key_1", "192.0.2.30", "404"} {
		if !strings.Contains(logs, want) {
			t.Errorf("no %q in the log:\n%s", want, logs)
		}
	}
	for _, secret := range []string{"secret-in", keyChars} {
		if strings.Contains(logs, secret) {
			t.Errorf("%q is in the log:\n%s", secret, logs)
		}
	}
}
