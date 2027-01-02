package core_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// AC-01 of SPEC-0016: the dispatcher in front of the native API (T-A06).

// The world behind the API and the recordings are in coretest, for the tests
// of the handlers too.
type (
	world    = coretest.World
	fixture  = coretest.Fixture
	settings = coretest.Settings
)

var keyChars = coretest.KeyChars

// compatKeys is one well-formed key of each kind, which no panel has.
var compatKeys = map[string]compat.Dialect{
	"ptlc_" + keyChars: compat.Pterodactyl,
	"ptla_" + keyChars: compat.Pterodactyl,
	"pacc_" + keyChars: compat.Pelican,
	"papp_" + keyChars: compat.Pelican,
}

// native records what the dispatcher lets through.
type native struct {
	w http.ResponseWriter
	r *http.Request
}

func (n *native) ServeHTTP(w http.ResponseWriter, r *http.Request) { n.w, n.r = w, r }

// front is an API in front of a recording native handler.
type front struct {
	handler  http.Handler
	native   *native
	settings *settings
	logs     *paneltest.Logs
	remote   string // address of the client, if not the one of httptest
}

func newFront(t testing.TB) *front {
	t.Helper()
	f := &front{native: &native{}, settings: &settings{}, logs: paneltest.NewLogs()}
	cfg := coretest.Config(f.settings, coretest.Stubs())
	cfg.Logger = f.logs.Logger()
	api, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.handler = api.Wrap(f.native)
	return f
}

// do sends a request and reports whether the native handler got it unchanged.
func (f *front) do(t testing.TB, method, target string, header http.Header) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	r.Header = header
	if f.remote != "" {
		r.RemoteAddr = f.remote
	}
	w := coretest.NewRecorder()
	*f.native = native{}
	f.handler.ServeHTTP(w, r)
	if f.native.r == nil {
		return w.ResponseRecorder, false
	}
	if f.native.r != r || f.native.w != http.ResponseWriter(w) || len(w.Header()) != 0 || w.Body.Len() != 0 {
		t.Fatalf("%s %s got to the native API, but not unchanged", method, target)
	}
	return w.ResponseRecorder, true
}

func bearer(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

var param = regexp.MustCompile(`\{[a-z_]+\}`)

// errorOf reads the one error of a compatible answer.
func errorOf(t testing.TB, w *httptest.ResponseRecorder) (code, detail, halvo string) {
	t.Helper()
	var body struct {
		Errors []struct {
			Code, Status, Detail string
			Meta                 struct {
				Halvo string `json:"halvo_code"`
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 {
		t.Fatalf("not one compatible error: %d %s (%v)", w.Code, w.Body, err)
	}
	e := body.Errors[0]
	if e.Status != strconv.Itoa(w.Code) || w.Header().Get("Content-Type") != "application/json" ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %s of %d, headers %v", e.Status, w.Code, w.Header())
	}
	return e.Code, e.Detail, e.Meta.Halvo
}

// Every native operation gets every request that has no compatible key, with
// the same request and response writer, so it is routed as without the
// dispatcher. A key in a cookie, a query or another scheme is no key.
//
// Task: TASK-0527 AC-01
// AC: SPEC-0016 AC-17
func TestNativeOperationsStayNative(t *testing.T) {
	f := newFront(t)
	key := "ptlc_" + keyChars
	credentials := map[string]http.Header{
		"none":                    {},
		"session":                 {"Cookie": {"__Host-halvo_session=abc"}},
		"native account key":      bearer("halvo_k_" + strings.Repeat("a", 40)),
		"native application key":  bearer("halvo_a_" + strings.Repeat("a", 40)),
		"unknown bearer":          bearer("eyJhbGciOiJFZERTQSJ9.e30.c2ln"),
		"compat key in a cookie":  {"Cookie": {"__Host-halvo_session=" + key + "; key=" + key}},
		"compat key as basic":     {"Authorization": {"Basic " + key}},
		"compat key bare":         {"Authorization": {key}},
		"compat key in a header":  {"X-Api-Key": {key}, "Proxy-Authorization": {"Bearer " + key}},
		"prefix inside the token": bearer("x" + key),
		"prefix in capitals":      bearer(strings.ToUpper(key)),
	}
	operations := 0
	for _, rule := range permissions.Rules() {
		operations++
		path := param.ReplaceAllString(rule.Path, "x")
		for name, header := range credentials {
			for _, target := range []string{path, path + "?token=" + key + "&authorization=Bearer%20" + key} {
				if _, ok := f.do(t, rule.Method, target, header); !ok {
					t.Errorf("%s (%s %s) with %s did not reach the native API", rule.OperationID, rule.Method, target, name)
				}
			}
		}
	}
	if operations < 300 {
		t.Fatalf("only %d native operations", operations)
	}
}

// A compatible key never gets to a native handler, on no path under the two
// prefixes and however the header is written.
//
// Task: TASK-0527 AC-01, negative case 1
// AC: SPEC-0016 AC-17
func TestAttackCompatKeyNeverReachesNative(t *testing.T) {
	f := newFront(t)
	paths := []string{"/api/client", "/api/client/", "/api/application", "/api/application/", "/api/client/%2e%2e/x", "/api/client%2Fservers",
		"/api/%63lient/servers", "/api/client/servers/%zz", "/api/application/" + strings.Repeat("a/", 40)}
	for _, rule := range permissions.Rules() {
		if core.Covers(rule.Path) {
			paths = append(paths, param.ReplaceAllString(rule.Path, "x"))
		}
	}
	for key := range compatKeys {
		headers := map[string]http.Header{
			"key":            bearer(key),
			"lower case":     {"Authorization": {"bearer " + key}},
			"tabs":           {"Authorization": {"Bearer\t " + key + " "}},
			"too short":      bearer(key[:20]),
			"only a prefix":  bearer(key[:5]),
			"too long":       bearer(key + "A"),
			"wrong alphabet": bearer(key[:47] + "-"),
			"twice":          {"Authorization": {"Bearer " + key, "Bearer " + key}},
			"after a native": {"Authorization": {"Bearer halvo_k_x", "Bearer " + key}},
			"with a session": {"Authorization": {"Bearer " + key}, "Cookie": {"__Host-halvo_session=abc"}},
		}
		for _, path := range paths {
			for name, header := range headers {
				for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, "BREW"} {
					r := httptest.NewRequestWithContext(t.Context(), method, "/", nil)
					target, err := r.URL.Parse(path)
					if err != nil {
						target = r.URL
						target.Path = strings.ReplaceAll(path, "%", "%25")
					}
					w, ok := f.do(t, method, target.RequestURI(), header)
					if ok {
						t.Fatalf("%s %s with %s %s reached the native API", method, path, key[:5], name)
					}
					if w.Code < 400 {
						t.Fatalf("%s %s with %s %s: %d", method, path, key[:5], name, w.Code)
					}
					if name != "key" && name != "lower case" && name != "tabs" && name != "with a session" && w.Code != http.StatusUnauthorized {
						t.Fatalf("%s %s with %s %s: %d, want 401", method, path, key[:5], name, w.Code)
					}
				}
			}
		}
	}
	if strings.Contains(f.logs.String(), keyChars) {
		t.Fatal("a log line holds a key")
	}
}

// The compatible key counts only under the two prefixes; the native API
// refuses it everywhere else itself.
//
// Task: TASK-0527 AC-01
func TestOtherPathsStayNative(t *testing.T) {
	f := newFront(t)
	for key := range compatKeys {
		for _, path := range []string{"/api", "/api/", "/api/system/health", "/api/clients", "/api/client-x", "/api/applications/users", "/"} {
			if _, ok := f.do(t, http.MethodGet, path, bearer(key)); !ok {
				t.Errorf("%s did not reach the native handler", path)
			}
		}
	}
}

// A switched off API, a malformed key and an unknown route in the shape and
// with the texts of the recordings.
//
// Task: TASK-0527 AC-01
func TestRefusalsBeforeTheKey(t *testing.T) {
	f := newFront(t)
	for key, dialect := range compatKeys {
		w, _ := f.do(t, http.MethodGet, "/api/client/does-not-exist", bearer(key))
		if code, detail, halvo := errorOf(t, w); w.Code != http.StatusNotFound || code != "NotFoundHttpException" || halvo != "not_found" ||
			detail != "The route api/client/does-not-exist could not be found." {
			t.Errorf("%s: unknown route: %d %s", dialect, w.Code, w.Body)
		}
		w, _ = f.do(t, http.MethodDelete, "/api/application/users", bearer(key))
		if code, detail, _ := errorOf(t, w); w.Code != http.StatusMethodNotAllowed || code != "MethodNotAllowedHttpException" ||
			w.Header().Get("Allow") != "GET, HEAD, POST" ||
			detail != "The DELETE method is not supported for route api/application/users. Supported methods: GET, HEAD, POST." {
			t.Errorf("%s: wrong method: %d %v %s", dialect, w.Code, w.Header(), w.Body)
		}
		// WHMCS falls back to the nest route after this 404 (D3).
		want := map[compat.Dialect]int{compat.Pterodactyl: http.StatusNotFound, compat.Pelican: http.StatusUnauthorized}[dialect]
		if w, _ = f.do(t, http.MethodGet, "/api/application/eggs/1", bearer(key)); w.Code != want {
			t.Errorf("%s: route of Pelican: %d, want %d", dialect, w.Code, want)
		}
		f.settings.Disabled = true
		for _, path := range []string{"/api/client", "/api/client/does-not-exist", "/api/application/users"} {
			w, _ = f.do(t, http.MethodGet, path, bearer(key))
			if code, detail, _ := errorOf(t, w); w.Code != http.StatusUnauthorized || code != "AuthenticationException" || detail != "Unauthenticated." {
				t.Errorf("%s: switched off: %d %s", dialect, w.Code, w.Body)
			}
		}
		f.settings.Disabled = false
	}
	f.settings.Err = errors.New("the database at 10.0.0.1 is away")
	w, _ := f.do(t, http.MethodGet, "/api/client", bearer("ptlc_"+keyChars))
	if _, detail, halvo := errorOf(t, w); w.Code != http.StatusInternalServerError || halvo != "internal" || strings.Contains(detail, "10.0.0.1") {
		t.Errorf("failed settings: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(f.logs.String(), "10.0.0.1") {
		t.Error("the cause of an internal error is not in the log")
	}
}

// Task: TASK-0527 AC-01 (D4)
// AC: SPEC-0016 AC-17
func TestPreflight(t *testing.T) {
	const listed = "https://billing.example"
	asks := func(origin, headers string) http.Header {
		return http.Header{"Origin": {origin}, "Access-Control-Request-Method": {"GET"}, "Access-Control-Request-Headers": {headers}}
	}
	for name, tc := range map[string]struct {
		path     string
		header   http.Header
		disabled bool
		methods  string
	}{
		"listed":                  {path: "/api/application/users", header: asks(listed, "authorization"), methods: "GET, HEAD, POST"},
		"several headers":         {path: "/api/client", header: asks(listed, "content-type, Authorization"), methods: "GET, HEAD"},
		"route of one dialect":    {path: "/api/application/eggs/1", header: asks(listed, "authorization"), methods: "GET, HEAD, DELETE"},
		"another origin":          {path: "/api/application/users", header: asks("https://evil.example", "authorization")},
		"origin as a prefix":      {path: "/api/application/users", header: asks(listed+".evil.example", "authorization")},
		"null origin":             {path: "/api/application/users", header: asks("null", "authorization")},
		"no authorization":        {path: "/api/application/users", header: asks(listed, "content-type")},
		"a name that contains it": {path: "/api/application/users", header: asks(listed, "x-authorization")},
		"unknown route":           {path: "/api/client/servers/x/console-token", header: asks(listed, "authorization")},
		"outside of the prefixes": {path: "/api/system/health", header: asks(listed, "authorization")},
		"switched off":            {path: "/api/application/users", header: asks(listed, "authorization"), disabled: true},
		"two origins": {path: "/api/application/users", header: http.Header{"Origin": {listed, "https://evil.example"},
			"Access-Control-Request-Headers": {"authorization"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFront(t)
			f.settings.Allowed, f.settings.Disabled = []string{"https://shop.example", listed}, tc.disabled
			w, wentNative := f.do(t, http.MethodOptions, tc.path, tc.header)
			if tc.methods == "" {
				if !wentNative {
					t.Fatalf("answered with %d %v instead of the native API", w.Code, w.Header())
				}
				return
			}
			want := http.Header{
				"Access-Control-Allow-Origin": {listed}, "Vary": {"Origin"}, "Access-Control-Max-Age": {"600"},
				"Access-Control-Allow-Methods": {tc.methods}, "Access-Control-Allow-Headers": {"Authorization, Content-Type, Accept"},
			}
			if wentNative || w.Code != http.StatusNoContent || len(w.Header()) != len(want) {
				t.Fatalf("%d %v", w.Code, w.Header())
			}
			for k, v := range want {
				if !slices.Equal(w.Header()[k], v) {
					t.Errorf("%s: %q, want %q", k, w.Header()[k], v)
				}
			}
		})
	}
}

// Only a listed origin may read an answer, never with a wildcard and never
// with credentials (D4).
//
// Task: TASK-0527 AC-01
func TestAnswerToOrigin(t *testing.T) {
	f := newFront(t)
	f.settings.Allowed = []string{"https://billing.example"}
	for origin, want := range map[string]string{"": "", "https://billing.example": "https://billing.example", "https://evil.example": "", "*": ""} {
		header := bearer("ptla_" + keyChars)
		if origin != "" {
			header.Set("Origin", origin)
		}
		w, _ := f.do(t, http.MethodGet, "/api/application/users", header)
		if w.Header().Get("Access-Control-Allow-Origin") != want || w.Header().Get("Access-Control-Allow-Credentials") != "" ||
			(w.Header().Get("Vary") == "Origin") != (origin != "") {
			t.Errorf("origin %q: %v", origin, w.Header())
		}
	}
}

// Every mapped route has exactly one handler; a list that lacks one or has
// another one does not start.
//
// Task: TASK-0527 AC-01
func TestHandlersMatchTheInventory(t *testing.T) {
	for name, change := range map[string]func(map[string]core.HandlerFunc){
		"missing":        func(h map[string]core.HandlerFunc) { delete(h, "A01") },
		"unknown":        func(h map[string]core.HandlerFunc) { h["A99"] = h["A01"] },
		"not applicable": func(h map[string]core.HandlerFunc) { h["C11"] = h["A01"] },
	} {
		handlers := coretest.Stubs()
		change(handlers)
		if _, err := core.New(coretest.Config(&settings{}, handlers)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// fieldsOf reads the entries of a validation error: field, rule and text.
func fieldsOf(t testing.TB, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var body struct {
		Errors []struct {
			Detail string
			Meta   struct {
				Field string `json:"source_field"`
				Rule  string
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	out := make([]string, len(body.Errors))
	for i, e := range body.Errors {
		out[i] = e.Meta.Field + " " + e.Meta.Rule + " " + e.Detail
	}
	return out
}

// newRequest returns a pointer to the type of the body of a route.
func newRequest(call *core.Call) any {
	return reflect.New(reflect.TypeOf(call.Route.Request)).Interface()
}
