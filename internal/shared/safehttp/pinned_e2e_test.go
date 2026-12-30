//go:build halvo_e2e

package safehttp

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A test build reaches a node on exactly the literal loopback address that it
// names, with TLS only by its key. Everything else is as in a release.
//
// Task: TASK-0698 AC-01, AC-02
func TestTestPeer(t *testing.T) {
	key := newPeerKey(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/console" {
			echo(w, r)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
	secure, _ := peerServer(t, key.cert, handler)
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)

	for name, tc := range map[string]struct {
		url string
		pin []byte
	}{"https": {secure.URL, key.pin}, "http": {plain.URL, nil}} {
		p, err := NewTestPeer(t.Context(), tc.url, tc.pin)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.url+"/", nil)
		resp, err := p.DoUpTo(req, 2)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if body, err := io.ReadAll(resp.Body); string(body) != "ok" || err != nil {
			t.Errorf("%s: %q, %v", name, body, err)
		}
		_ = resp.Body.Close()
		conn, err := p.DialWebSocket(t.Context(), "/console", nil, 10)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = conn.CloseNow()
		p.CloseIdleConnections()
	}

	wrong, err := NewTestPeer(t.Context(), secure.URL, newPeerKey(t).pin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peerSend(wrong, http.MethodGet, secure.URL+"/", ""); !errors.Is(err, ErrPeerKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
	port := plain.URL[strings.LastIndexByte(plain.URL, ':'):]
	for address, pin := range map[string][]byte{
		plain.URL + "?a": key.pin, "http://127.0.0.1" + port: key.pin, "https://127.0.0.1" + port: nil,
		"http://localhost" + port: nil, "http://10.0.0.5" + port: nil, "http://192.0.2.1" + port: nil, "http://169.254.169.254": nil, "http://[::ffff:127.0.0.1]" + port: nil,
		"https://10.0.0.5" + port: nil, "https://169.254.169.254": key.pin, "ftp://127.0.0.1" + port: nil, "http://127.0.0.1" + port + "/x": nil,
	} {
		if p, err := NewTestPeer(t.Context(), address, pin); err == nil {
			t.Errorf("%s with a key of %d bytes: %s", address, len(pin), p.BaseURL())
		}
	}
}
