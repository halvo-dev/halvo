package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const extraOrigin = "https://games.example.com"

// otherOrigins are not in the list, whatever they look like.
var otherOrigins = []string{
	"https://evil.example", "http://games.example.com", "https://games.example.com:8443", "https://games.example.com/", "https://games.example.com/console",
	"https://GAMES.example.com", "https://a.games.example.com", "https://games.example.com.evil.example", "https://*.example.com", "*", "null", extraOrigin + ", " + panelOrigin,
}

// withExtra gives the data path the panel's origin and extra ones.
func withExtra(t *testing.T, extra *[]string) *OriginSet {
	t.Helper()
	set, err := NewOriginSet(panelOrigin, nil)
	if err != nil {
		t.Fatal(err)
	}
	set.Extra = func() []string { return *extra }
	return set
}

// send sends r and checks what holds for every answer of the data path: a page
// never gets to use the cookies of its visitor (T-D12).
func (h *filesHarness) send(t *testing.T, r *http.Request) (response, string) {
	t.Helper()
	client := h.start().Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r.URL.Scheme, r.URL.Host, r.RequestURI = "http", h.server.Listener.Addr().String(), ""
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if v, ok := res.Header["Access-Control-Allow-Credentials"]; ok {
		t.Errorf("%s %s: Access-Control-Allow-Credentials %q", r.Method, r.URL.Path, v)
	}
	if res.Header.Get("Access-Control-Allow-Origin") == "*" {
		t.Errorf("%s %s: any origin is allowed", r.Method, r.URL.Path)
	}
	if cookies := res.Header["Set-Cookie"]; len(cookies) > 0 && r.Header.Get("Origin") != panelOrigin {
		t.Errorf("%s %s gives a page of %s a cookie: %q", r.Method, r.URL.Path, r.Header.Get("Origin"), cookies)
	}
	if res.StatusCode < 400 {
		return response{StatusCode: res.StatusCode, Header: res.Header}, ""
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{StatusCode: res.StatusCode, Header: res.Header}, problemCode(t, body)
}

// An extra origin may use every endpoint that takes a token, except those that
// answer with the cookie of a download session. No other origin may use any.
//
// Task: TASK-0583 AC-02
func TestExtraOriginsUseTheEndpointsWithAToken(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Origins = withExtra(t, &[]string{"https://other.example.com", extraOrigin})
	var refused []string
	for _, ep := range datapath.Endpoints() {
		request := func(origin string) (response, string) {
			r := endpointRequest(t, h, ep, "no-token")
			r.Header.Set("Origin", origin)
			return h.send(t, r)
		}
		if res, code := request(panelOrigin); code == string(apierrors.CrossOriginRejected) || res.Header.Get("Access-Control-Allow-Origin") != panelOrigin {
			t.Errorf("%s from the panel: %d %s %v", ep.OperationID, res.StatusCode, code, res.Header)
		}
		res, code := request(extraOrigin)
		if code == string(apierrors.CrossOriginRejected) {
			refused = append(refused, ep.OperationID)
			if res.StatusCode != http.StatusForbidden || res.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s refuses with %d %v", ep.OperationID, res.StatusCode, res.Header)
			}
		} else if res.Header.Get("Access-Control-Allow-Origin") != extraOrigin || !slices.Contains(res.Header.Values("Vary"), "Origin") || res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s from an extra origin: %d %s %v", ep.OperationID, res.StatusCode, code, res.Header)
		}
		for _, origin := range otherOrigins {
			if origin == "null" && nullOrigin(ep.OperationID) {
				continue // a form of the panel, TestNullOriginSingleUseRoutes
			}
			if res, code := request(origin); res.StatusCode != http.StatusForbidden || code != string(apierrors.CrossOriginRejected) || res.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s from %q: %d %s %v", ep.OperationID, origin, res.StatusCode, code, res.Header)
			}
		}
	}
	slices.Sort(refused)
	if want := []string{"createDownloadSession", "downloadBackup"}; !slices.Equal(refused, want) {
		t.Errorf("an extra origin is refused by %v, want %v", refused, want)
	}
}

// No endpoint gives an extra origin a cookie, also when its token is good: send
// checks the answers.
//
// Task: TASK-0583 AC-02
func TestExtraOriginsGetNoCookie(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Origins = withExtra(t, &[]string{extraOrigin})
	h.write("a.txt", "content")
	served := 0
	for _, ep := range datapath.Endpoints() {
		scope := tokens.Scope(ep.Scope)
		token := tokens.DataPathRequest{NodeID: h.nodeID, UserID: h.userID, ServerID: h.serverID, Scope: scope, Perms: tokens.AllowedPerms(scope), AuthVersion: 1, GrantGeneration: 1, Lifetime: DownloadTokenLifetime}
		r := endpointRequest(t, h, ep, h.tokenFor(token))
		r.Header.Set("Origin", extraOrigin)
		res, code := h.send(t, r)
		if startsSession(ep.OperationID) {
			if code != string(apierrors.CrossOriginRejected) {
				t.Errorf("%s: %d %s", ep.OperationID, res.StatusCode, code)
			}
			continue
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			t.Errorf("%s did not take the token: %d %s", ep.OperationID, res.StatusCode, code)
		}
		if res.StatusCode < 300 {
			served++
		}
	}
	if served < 5 {
		t.Errorf("only %d endpoints served the request", served)
	}
}

// A session refuses an extra origin itself, also for an operation that nobody
// added to startsSession, and gives its backup export back.
//
// Task: TASK-0583 AC-02
func TestStartSessionRefusesExtraOrigins(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Origins = withExtra(t, &[]string{extraOrigin})
	for origin, want := range map[string]int{"": http.StatusSeeOther, "null": http.StatusSeeOther, panelOrigin: http.StatusSeeOther, extraOrigin: http.StatusForbidden, "https://evil.example": http.StatusForbidden} {
		released := 0
		w, r := httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		req := &request{w: w, r: r, ctx: r.Context(), serverID: h.serverID, claims: tokens.DataPathClaims{UserID: h.userID, AuthVersion: 1, GrantGeneration: 1}}
		h.files.startSession(req, &downloadSession{backup: &backupSession{release: func() { released++ }}}, func(id string) string { return "/" + id })
		if refused := want == http.StatusForbidden; w.Code != want || (w.Header().Get("Set-Cookie") == "") != refused || (w.Header().Get("Location") == "") != refused || (released == 1) != refused {
			t.Errorf("from %q: %d %v, released %d times", origin, w.Code, w.Header(), released)
		}
	}
	if n := len(h.files.sessions.sessions); n != 3 {
		t.Errorf("%d sessions, want those of the panel", n)
	}
}

// Every operation that sets the cookie of a download session refuses extra
// origins, and so does every read with it.
//
// Task: TASK-0583 AC-02
func TestExtraOriginsHaveNoDownloadSessions(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Origins = withExtra(t, &[]string{extraOrigin})
	h.write("a.txt", "content")
	location, cookie := h.exchange(t, "a.txt", header("Origin", panelOrigin))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if res, body := h.session(t, method, location, cookie, header("Origin", extraOrigin)); res.StatusCode != http.StatusForbidden || strings.Contains(string(body), "content") || res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s with the cookie from an extra origin: %d %s %v", method, res.StatusCode, body, res.Header)
		}
	}
	if res, body := h.session(t, http.MethodGet, location, cookie, header("Origin", panelOrigin)); res.StatusCode != http.StatusOK || string(body) != "content" {
		t.Errorf("from the panel: %d %s", res.StatusCode, body)
	}
	for _, ep := range datapath.SessionEndpoints() {
		r := endpointRequest(t, h, ep, "")
		r.URL.Path = strings.ReplaceAll(r.URL.Path, "{session_id}", ids.New(ids.DownloadSession))
		r.Header.Set("Origin", extraOrigin)
		client := h.start().Client()
		r.URL.Scheme, r.URL.Host, r.RequestURI = "http", h.server.Listener.Addr().String(), ""
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden || res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s from an extra origin: %d %v", ep.OperationID, res.StatusCode, res.Header)
		}
	}
}

// The answer to a preflight has the origin that asked and, if asked for, the
// header for a private network; both only for an allowed origin.
//
// Task: TASK-0583 AC-02
func TestPreflight(t *testing.T) {
	h := newFilesHarness(t)
	h.files.Origins = withExtra(t, &[]string{extraOrigin})
	preflight := func(path, origin, private string) (response, string) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, "http://daemon/api/servers/"+h.serverID+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Access-Control-Request-Method", http.MethodGet)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if private != "" {
			r.Header.Set("Access-Control-Request-Private-Network", private)
		}
		return h.send(t, r)
	}
	const allow, allowPrivate = "Access-Control-Allow-Origin", "Access-Control-Allow-Private-Network"
	session := "/fs/download-sessions/" + ids.New(ids.DownloadSession)
	paths := map[string]bool{"/fs/download-sessions": false, session: false} // whether an extra origin may use the path
	for _, ep := range datapath.Endpoints() {
		if ep.CredentialFormField == "" {
			paths[strings.TrimPrefix(strings.NewReplacer("{server_id}", h.serverID, "{operation_id}", ids.New(ids.FileOperation)).Replace(ep.Path), "/api/servers/"+h.serverID)] = true
		}
	}
	for path, extra := range paths {
		for origin, allowed := range map[string]bool{panelOrigin: true, extraOrigin: extra} {
			for private, want := range map[string]string{"": "", "true": "true", "false": "", "TRUE": "", "true, true": ""} {
				res, code := preflight(path, origin, private)
				if !allowed {
					if res.StatusCode != http.StatusForbidden || code != string(apierrors.CrossOriginRejected) || res.Header.Get(allow) != "" || res.Header.Get(allowPrivate) != "" {
						t.Errorf("%s from %s: %d %s %v", path, origin, res.StatusCode, code, res.Header)
					}
					continue
				}
				if res.StatusCode != http.StatusNoContent || res.Header.Get(allow) != origin || res.Header.Get("Vary") != "Origin" || res.Header.Get(allowPrivate) != want {
					t.Errorf("%s from %s, private network %q: %d %s %v", path, origin, private, res.StatusCode, code, res.Header)
				}
			}
		}
		for _, origin := range append([]string{""}, otherOrigins...) {
			if res, code := preflight(path, origin, "true"); res.StatusCode != http.StatusForbidden || code != string(apierrors.CrossOriginRejected) || res.Header.Get(allow) != "" || res.Header.Get(allowPrivate) != "" {
				t.Errorf("%s from %q: %d %s %v", path, origin, res.StatusCode, code, res.Header)
			}
		}
	}
}

// The pattern for the WebSocket library matches its origin and nothing else.
//
// Task: TASK-0583 AC-02
func TestOriginPattern(t *testing.T) {
	for origin, other := range map[string]string{
		"https://[2001:db8::1]:8443": "https://2:8443",
		"https://[2001:db8::1]":      "https://2",
		"https://*.example.com":      "https://a.example.com",
		"https://a?.example.com":     "https://ab.example.com",
		`https://\a.example.com`:     "https://a.example.com",
		extraOrigin:                  "https://games.example.net",
	} {
		pattern := originPattern.Replace(origin)
		if ok, err := path.Match(pattern, origin); err != nil || !ok {
			t.Errorf("%s does not match %s: %v", pattern, origin, err)
		}
		if ok, err := path.Match(pattern, other); err != nil || ok {
			t.Errorf("%s matches %s: %v", pattern, other, err)
		}
	}
}

// Both WebSockets take the extra origins of the moment, and no other.
//
// Task: TASK-0583 AC-02
func TestExtraOriginsOpenTheWebSockets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		extra := []string{extraOrigin}
		h.handler.Origins = withExtra(t, &extra)
		mux := http.NewServeMux()
		mux.Handle("GET /api/servers/{server_id}/console", h.handler)
		mux.Handle("GET /api/servers/{server_id}/install/stream", h.handler.InstallStream())
		h.server.Handler = mux
		dial := func(path, origin string) int {
			conn, res, err := websocket.Dial(t.Context(), "ws://127.0.0.1:8080/api/servers/"+h.serverID+path, &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": {origin}}})
			if err != nil && res == nil {
				t.Fatal(err)
			}
			if res.Body != nil {
				_ = res.Body.Close()
			}
			if conn != nil {
				_ = conn.CloseNow()
			}
			return res.StatusCode
		}
		const ipv6, ipv6Port, panelIPv6 = "https://[2001:db8::1]", "https://[2001:db8::2]:8443", "https://[2001:db8::3]:8443"
		for _, path := range []string{"/console", "/install/stream"} {
			extra = []string{extraOrigin, ipv6, ipv6Port}
			h.handler.Origins = withExtra(t, &extra)
			for _, origin := range []string{panelOrigin, extraOrigin, ipv6, ipv6Port} {
				if status := dial(path, origin); status != http.StatusSwitchingProtocols {
					t.Errorf("%s from %s: %d", path, origin, status)
				}
			}
			for _, origin := range slices.Concat(otherOrigins, []string{ipv6 + ":8443", "https://[2001:db8::2]", "https://[2001:db8::4]", "https://2", panelIPv6}) {
				if status := dial(path, origin); status != http.StatusForbidden {
					t.Errorf("%s from %q: %d", path, origin, status)
				}
			}
			extra = nil
			if status := dial(path, extraOrigin); status != http.StatusForbidden {
				t.Errorf("%s from an origin that was removed: %d", path, status)
			}
			// A panel that is opened by its IPv6 address.
			set, err := NewOriginSet(panelIPv6, nil)
			if err != nil {
				t.Fatal(err)
			}
			h.handler.Origins = set
			if status := dial(path, panelIPv6); status != http.StatusSwitchingProtocols {
				t.Errorf("%s from the panel at %s: %d", path, panelIPv6, status)
			}
		}
	})
}
