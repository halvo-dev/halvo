package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"
	gen "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// proxies is the proxy configuration of a node.
type proxies struct {
	trusted []string
	edge    string
}

func (p proxies) TrustedProxies(context.Context) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range p.trusted {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}
func (p proxies) Edge(context.Context) string                     { return p.edge }
func (p proxies) CloudflareRanges(context.Context) []netip.Prefix { return clientip.CloudflareRanges() }

// peerHeader sets the socket peer of a test request.
const peerHeader = "Test-Peer"

// behind puts the resolver with the proxies in front of h, which must not have
// answered a request yet.
func (h *filesHarness) behind(p proxies) {
	next := RealIP(p, h.files.Logger, h.handler)
	h.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peer := r.Header.Get(peerHeader); peer != "" {
			r.RemoteAddr = peer
		}
		next.ServeHTTP(w, r)
	})
}

func problemCode(t *testing.T, body []byte) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return p.Code
}

// The client is the forwarded address only behind a trusted proxy. The vectors
// of the resolver itself are in internal/shared/clientip.
//
// Task: TASK-0583 AC-01
func TestTheClientOfARequest(t *testing.T) {
	hops := func(n int) string { return strings.TrimSuffix(strings.Repeat("10.0.0.9,", n), ",") }
	proxy, cloudflare := proxies{trusted: []string{"10.0.0.0/8", "2001:db8:ff::/48"}}, proxies{trusted: []string{"10.0.0.0/8"}, edge: clientip.EdgeCloudflare}
	for _, tc := range []struct {
		name    string
		cfg     proxies
		peer    string
		headers http.Header
		want    string // "" is refused
	}{
		{"no proxy is trusted", proxies{}, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7"}}, "10.0.0.2"},
		{"spoofed by a client", proxy, "203.0.113.9:4000", http.Header{"X-Forwarded-For": {"198.51.100.7"}, "Cf-Connecting-Ip": {"198.51.100.8"}, "X-Real-Ip": {"198.51.100.9"}, "Forwarded": {"for=198.51.100.9"}}, "203.0.113.9"},
		{"garbage of a client", proxy, "203.0.113.9:4000", http.Header{"X-Forwarded-For": {"x", strings.Repeat("y", 8000)}}, "203.0.113.9"},
		{"a trusted proxy", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7"}}, "198.51.100.7"},
		{"a trusted proxy without a header", proxy, "10.0.0.2:4000", nil, "10.0.0.2"},
		{"several trusted hops", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7, 10.0.0.9, 2001:db8:ff::1"}}, "198.51.100.7"},
		{"a client that adds a hop in front", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"192.0.2.1, unknown, 198.51.100.7, 10.0.0.9"}}, "198.51.100.7"},
		{"an IPv4 peer in IPv6", proxy, "[::ffff:10.0.0.2]:4000", http.Header{"X-Forwarded-For": {"::ffff:198.51.100.7"}}, "198.51.100.7"},
		{"an IPv4 client in IPv6 that is no proxy", proxy, "[::ffff:203.0.113.9]:4000", http.Header{"X-Forwarded-For": {"198.51.100.7"}}, "203.0.113.9"},
		{"an IPv6 client", proxy, "[2001:db8:ff::2]:4000", http.Header{"X-Forwarded-For": {"2001:db8::7"}}, "2001:db8::7"},
		{"Cloudflare", cloudflare, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7, 173.245.48.5"}, "Cf-Connecting-Ip": {"198.51.100.7"}}, "198.51.100.7"},
		{"not from Cloudflare", cloudflare, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7"}, "Cf-Connecting-Ip": {"192.0.2.1"}}, "198.51.100.7"},
		{"Cloudflare without the edge mode", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"173.245.48.5"}, "Cf-Connecting-Ip": {"192.0.2.1"}}, "173.245.48.5"},

		{"a name", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"client.example.com"}}, ""},
		{"an empty value", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {""}}, ""},
		{"an address with a port", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7:4000"}}, ""},
		{"an address with a zone", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"fe80::1%eth0"}}, ""},
		{"two headers", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {"198.51.100.7", "198.51.100.8"}}, ""},
		{"20 hops", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {hops(20)}}, "10.0.0.9"},
		{"21 hops", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {hops(21)}}, ""},
		{"2049 bytes", proxy, "10.0.0.2:4000", http.Header{"X-Forwarded-For": {strings.Repeat(" ", 2049-len("198.51.100.7")) + "198.51.100.7"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			handler := RealIP(tc.cfg, slog.New(slog.DiscardHandler), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				from := requestOrigin(r)
				got = from.Client.String()
				if from.Peer != clientip.Peer(r) {
					t.Errorf("the peer is %s", from.Peer)
				}
			}))
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			r.RemoteAddr = tc.peer
			for name, values := range tc.headers {
				r.Header[name] = values
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if got != tc.want {
				t.Fatalf("client %q, want %q", got, tc.want)
			}
			if tc.want != "" {
				return
			}
			if w.Code != http.StatusBadRequest || problemCode(t, w.Body.Bytes()) != string(apierrors.BadRequest) || w.Header().Get("Connection") != "close" || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("refused with %d %v %s", w.Code, w.Header(), w.Body)
			}
		})
	}
}

// The log names the proxy that sends invalid headers, once in a minute and
// without what a client can write into them.
//
// Task: TASK-0583 AC-01
func TestInvalidForwardingHeadersAreLoggedOnceAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		handler := RealIP(proxies{trusted: []string{"10.0.0.0/8"}}, slog.New(slog.NewTextHandler(&out, nil)), http.NotFoundHandler())
		request := func() {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.2:4000"
			r.Header.Set("X-Forwarded-For", "forged-by-a-client")
			handler.ServeHTTP(httptest.NewRecorder(), r)
		}
		for range 5 {
			request()
		}
		if log := out.String(); strings.Count(log, "peer_ip=10.0.0.2") != 1 || strings.Contains(log, "forged-by-a-client") {
			t.Fatalf("log %q", log)
		}
		synctest.Sleep(refusalLogInterval)
		request()
		if n := strings.Count(out.String(), "\n"); n != 2 {
			t.Fatalf("%d lines after a minute, want 2", n)
		}
	})
}

// The per-IP limits count the client: headers of an untrusted peer change
// nothing, and the clients behind a trusted proxy have limits of their own.
//
// Task: TASK-0583 AC-01, negative 1
func TestForgedHeadersDoNotChangeTheLimitsOfAnAddress(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "content")
	h.behind(proxies{trusted: []string{"10.0.0.0/8"}})
	const full, fullBlock = "203.0.113.9", "2001:db8::/64"
	h.files.mu.Lock()
	for _, key := range []string{full, fullBlock} {
		h.files.ipActive[key], h.files.preIP[key] = RequestsPerIP, PreParsePerIP
	}
	h.files.mu.Unlock()
	entries := func(peer, forwarded string) int {
		res, _ := h.do(http.MethodGet, "/entries?path=.", readToken(h), nil, header(peerHeader, peer), header("X-Forwarded-For", forwarded))
		return res.StatusCode
	}
	download := func(peer, forwarded string) int {
		res, _ := h.do(http.MethodPost, "/download", "", strings.NewReader(url.Values{"token": {readToken(h)}, "path": {"a.txt"}}.Encode()), header("Content-Type", formContent), header(peerHeader, peer), header("X-Forwarded-For", forwarded))
		return res.StatusCode
	}
	for _, tc := range []struct {
		name, peer, forwarded string
		want                  int
	}{
		{"its own address", full + ":4000", "", http.StatusTooManyRequests},
		{"a forged address", full + ":4000", "198.51.100.7", http.StatusTooManyRequests},
		{"another forged address", full + ":4000", "198.51.100.8, 10.0.0.2", http.StatusTooManyRequests},
		{"the address in IPv6", "[::ffff:" + full + "]:4000", "198.51.100.7", http.StatusTooManyRequests},
		{"another address of the /64", "[2001:db8::1234]:4000", "198.51.100.7", http.StatusTooManyRequests},
		{"behind the proxy", "10.0.0.2:4000", full, http.StatusTooManyRequests},
		{"behind the proxy with a forged hop", "10.0.0.2:4000", "198.51.100.7, " + full, http.StatusTooManyRequests},
		{"the /64 behind the proxy", "10.0.0.2:4000", "2001:db8::99", http.StatusTooManyRequests},
		{"another client behind the proxy", "10.0.0.2:4000", "198.51.100.7", http.StatusOK},
		{"another client that names the full one", "198.51.100.7:4000", full, http.StatusOK},
	} {
		set := func(peer, forwarded string) (int, int) {
			if forwarded == "" {
				forwarded = "ignored"
			}
			return entries(peer, forwarded), download(peer, forwarded)
		}
		if a, b := set(tc.peer, tc.forwarded); a != tc.want || b != tc.want {
			t.Errorf("%s: entries %d, download %d, want %d", tc.name, a, b, tc.want)
		}
	}
	// A download session takes the slot of the same client.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.2:4000"
	r.Header.Set("X-Forwarded-For", full)
	RealIP(proxies{trusted: []string{"10.0.0.0/8"}}, h.files.Logger, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, ok := h.files.ipSlot(r); ok {
			t.Error("a download session of the full address got a slot")
		}
	})).ServeHTTP(httptest.NewRecorder(), r)
}

// A list of proxies that trusts too much cannot lift the limit of a token.
//
// Task: TASK-0583 AC-01
func TestForgedHeadersDoNotLiftTheLimitOfAToken(t *testing.T) {
	h := newFilesHarness(t)
	h.behind(proxies{trusted: []string{"0.0.0.0/1", "128.0.0.0/1"}})
	token := readToken(h)
	refused := false
	for i := range 4 * TokenBurst {
		res, body := h.do(http.MethodGet, "/entries?path=.", token, nil, header("X-Forwarded-For", "2001:db8:"+strconv.FormatInt(int64(i), 16)+"::1"))
		if res.StatusCode == http.StatusTooManyRequests && problemCode(t, body) == string(apierrors.RateLimited) {
			refused = true
			break
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, res.StatusCode, body)
		}
	}
	if !refused {
		t.Fatal("the token has no limit with a new forged address for every request")
	}
}

// The activity names the client, and the log also the socket peer.
//
// Task: TASK-0583 AC-01
func TestActivityAndLogNameTheClient(t *testing.T) {
	h := newFilesHarness(t)
	h.withActivity()
	h.behind(proxies{trusted: []string{"10.0.0.0/8"}})
	proxied := []reqOpt{header(peerHeader, "10.0.0.2:4000"), header("X-Forwarded-For", "198.51.100.7")}
	if res, body := h.do(http.MethodPost, "/directories", writeToken(h), strings.NewReader(`{"path":"dir"}`), proxied...); res.StatusCode >= 300 {
		t.Fatal(res.StatusCode, string(body))
	}
	events := drainActivity(t, h.db)
	if len(events) != 1 || events[0].GetIp() != "198.51.100.7" {
		t.Fatalf("events %v", events)
	}
	h.files.InstallLogDir = "/dev/null/not-a-directory"
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.start().URL+"/api/servers/"+h.serverID+"/install/log", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+h.token(tokens.ScopeInstallRead))
	for _, o := range proxied {
		o(r)
	}
	if status, body := sendReq(t, h, r); status != http.StatusInternalServerError {
		t.Fatal(status, body)
	}
	if log := h.logs.String(); !strings.Contains(log, "client_ip=198.51.100.7 peer_ip=10.0.0.2") {
		t.Fatalf("log %q", log)
	}
}

// The console counts and records the client, too.
//
// Task: TASK-0583 AC-01, negative 1
func TestTheConsoleSeesTheClient(t *testing.T) {
	for name, tc := range map[string]struct {
		trusted []string
		want    string
	}{"behind a trusted proxy": {[]string{"127.0.0.0/8"}, "198.51.100.7"}, "forged by a client": {nil, "127.0.0.1"}} {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(t.Context(), t.TempDir(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			synctest.Test(t, func(t *testing.T) {
				h := newSocketHarness(t)
				defer h.close()
				h.handler.Activity = &activity.Recorder{Sink: db}
				h.server.Handler = RealIP(proxies{trusted: tc.trusted}, slog.New(slog.DiscardHandler), h.handler.Handler())
				dial := func(forwarded string) (*websocket.Conn, int) {
					conn, res, err := websocket.Dial(t.Context(), "ws://127.0.0.1:8080/api/servers/"+h.serverID+"/console", &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": {h.handler.Origin}, "X-Forwarded-For": {forwarded}}})
					if res != nil && res.Body != nil {
						_ = res.Body.Close()
					}
					if err != nil && res == nil {
						t.Fatal(err)
					}
					return conn, res.StatusCode
				}
				conn, status := dial("198.51.100.7")
				if status != http.StatusSwitchingProtocols {
					t.Fatal(status)
				}
				auth(t, h, conn, []string{tokens.PermConsoleCommand})
				send(t, conn, ws.ClientCommand{Line: "say hi"})
				if _, ok := read(t, conn).(ws.ServerOutput); !ok {
					t.Fatal("the command was not run")
				}
				waiting, status := dial("198.51.100.7") // counts by address without a token
				if status != http.StatusSwitchingProtocols {
					t.Fatal(status)
				}
				h.handler.mu.Lock()
				counted := h.handler.pre[tc.want]
				h.handler.mu.Unlock()
				if counted != 1 {
					t.Errorf("%s has %d connections, want 1", tc.want, counted)
				}
				for range consolesPerAddress {
					more, _ := dial("198.51.100.7")
					defer func() { _ = more.CloseNow() }()
				}
				if _, _, err := waiting.Read(t.Context()); websocket.CloseStatus(err) != 4408 {
					t.Errorf("over the limit of %s: %v", tc.want, err)
				}
				_ = conn.CloseNow()
			})
			events := drainActivity(t, db)
			if len(events) != 1 || events[0].GetEvent() != string(gen.ServerConsoleCommand) || events[0].GetIp() != tc.want {
				t.Errorf("events %v, want a command from %s", events, tc.want)
			}
		})
	}
}
