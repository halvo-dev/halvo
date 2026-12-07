package safehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func localTransport(t *testing.T, u LocalUpstream) http.RoundTripper {
	t.Helper()
	tr, err := NewLocalUpstreamTransport(u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.(interface{ CloseIdleConnections() }).CloseIdleConnections)
	return tr
}

func localRequest(t *testing.T, tr http.RoundTripper, target string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestLocalUpstreamPinnedDialAndEnvironment(t *testing.T) {
	var pinnedHits, proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	pinned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pinnedHits.Add(1)
		if r.Proto != "HTTP/1.1" || r.Host != "unresolvable.invalid:9999" {
			t.Errorf("unexpected request protocol or host: %s %s", r.Proto, r.Host)
		}
		_, _ = io.WriteString(w, "pinned")
	}))
	t.Cleanup(pinned.Close)
	tr := localTransport(t, LocalUpstream{Network: "tcp", Address: pinned.Listener.Addr().String()})
	resp := localRequest(t, tr, "http://unresolvable.invalid:9999/data")
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "pinned" || pinnedHits.Load() != 1 || proxyHits.Load() != 0 {
		t.Fatal(string(data), err, pinnedHits.Load(), proxyHits.Load())
	}
	if _, exposed := tr.(*http.Transport); exposed {
		t.Fatal("mutable transport exposed")
	}
}

func TestLocalUpstreamUnixSocket(t *testing.T) {
	// Keep sun_path below the macOS/Linux limits even when testing.T's generated
	// temporary path includes a long test name.
	dir, err := os.MkdirTemp("", "hlu-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	address := filepath.Join(dir, "rest.sock")
	lc := net.ListenConfig{}
	listener, err := lc.Listen(context.Background(), "unix", address)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Error("HTTP/2 used for local upstream")
		}
		_, _ = io.WriteString(w, "unix")
	}))
	if err = server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	resp := localRequest(t, localTransport(t, LocalUpstream{Network: "unix", Address: address}), "http://ignored.invalid/repo")
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "unix" {
		t.Fatal(string(data), err)
	}
}

func TestLocalUpstreamReturnsRedirectUnchanged(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", "https://169.254.169.254/metadata")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	resp := localRequest(t, localTransport(t, LocalUpstream{Network: "tcp", Address: server.Listener.Addr().String()}), "http://ignored.invalid/repo")
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "https://169.254.169.254/metadata" || hits.Load() != 1 {
		t.Fatal(resp.StatusCode, resp.Header, hits.Load())
	}
}

func TestAttackLocalUpstreamRejectsUnsafeConfiguration(t *testing.T) {
	for _, u := range []LocalUpstream{
		{}, {Network: "tcp"}, {Network: "unix"}, {Network: "udp", Address: "127.0.0.1:80"},
		{Network: "unix", Address: "relative/rest.sock"}, {Network: "unix", Address: "\x00abstract"},
		{Network: "tcp", Address: "localhost:80"}, {Network: "tcp", Address: "example.com:80"},
		{Network: "tcp", Address: "10.0.0.1:80"}, {Network: "tcp", Address: "8.8.8.8:80"},
		{Network: "tcp", Address: "0.0.0.0:80"}, {Network: "tcp", Address: "169.254.169.254:80"},
		{Network: "tcp", Address: "[::]:80"}, {Network: "tcp", Address: "[fc00::1]:80"},
		{Network: "tcp", Address: "[::1%lo0]:80"}, {Network: "tcp", Address: "127.0.0.1:0"},
		{Network: "tcp", Address: "127.0.0.1:65536"}, {Network: "tcp", Address: "127.0.0.1:80\n"},
		{Network: "tcp", Address: "127.0.0.1:http"},
		{Network: "tcp", Address: "127.0.0.1:80", ResponseHeaderTimeout: -1},
		{Network: "tcp", Address: "127.0.0.1:80", ResponseHeaderTimeout: ResponseHeaderTimeout + time.Nanosecond},
		{Network: "tcp", Address: "127.0.0.1:80", IdleConnTimeout: -1},
		{Network: "tcp", Address: "127.0.0.1:80", IdleConnTimeout: IdleConnTimeout + time.Nanosecond},
		{Network: "tcp", Address: "127.0.0.1:80", MaxIdleConns: -1},
		{Network: "tcp", Address: "127.0.0.1:80", MaxIdleConns: maxLocalIdleConns + 1},
	} {
		if _, err := NewLocalUpstreamTransport(u); !errors.Is(err, ErrLocalUpstream) {
			t.Errorf("accepted invalid local upstream %+v: %v", u, err)
		}
	}
	for _, address := range []string{"127.0.0.1:80", "127.0.0.2:80", "[::1]:80", "[::ffff:127.0.0.1]:80"} {
		localTransport(t, LocalUpstream{Network: "tcp", Address: address})
	}
}

func TestAttackLocalUpstreamRejectsTLSAndUpgrades(t *testing.T) {
	tr := localTransport(t, LocalUpstream{Network: "tcp", Address: "127.0.0.1:1"})
	for _, tc := range []struct{ method, target, upgrade string }{
		{http.MethodGet, "https://ignored.invalid/repo", ""},
		{http.MethodConnect, "http://ignored.invalid/repo", ""},
		{http.MethodGet, "http://ignored.invalid/repo", "h2c"},
	} {
		req, err := http.NewRequestWithContext(context.Background(), tc.method, tc.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Upgrade", tc.upgrade)
		resp, err := tr.RoundTrip(req)
		if resp != nil {
			defer func() { _ = resp.Body.Close() }()
		}
		if !errors.Is(err, ErrWrongAuthority) {
			t.Fatal(err)
		}
	}
}

func TestLocalUpstreamBounds(t *testing.T) {
	tr := localTransport(t, LocalUpstream{Network: "tcp", Address: "127.0.0.1:1"}).(*localUpstreamTransport).transport
	if tr.ResponseHeaderTimeout != ResponseHeaderTimeout || tr.IdleConnTimeout != IdleConnTimeout || tr.MaxIdleConns != defaultLocalIdleConns || tr.MaxResponseHeaderBytes != MaxResponseHeaderBytes || !tr.Protocols.HTTP1() || tr.Protocols.HTTP2() || tr.Protocols.UnencryptedHTTP2() || tr.Proxy != nil {
		t.Fatal("local transport defaults violate policy")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("x", MaxResponseHeaderBytes+1))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	limited := localTransport(t, LocalUpstream{Network: "tcp", Address: server.Listener.Addr().String(), ResponseHeaderTimeout: time.Second, IdleConnTimeout: time.Second, MaxIdleConns: 1})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://ignored.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := limited.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("oversized upstream headers accepted")
	}
}
