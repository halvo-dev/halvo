package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

// R1: the new panel origin must work live and after the persisted settings
// are reopened. Both browser surfaces retain their exact-origin checks.
func TestReviewPublicURLBrowserOriginsLiveAndRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	origins, err := NewOriginSet("https://Old.example:443", nil)
	if err != nil {
		t.Fatal(err)
	}
	next := []string{"https://old.example", "https://new.example"}
	if err := db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 2, PanelOrigins: next}); err != nil {
		t.Fatal(err)
	}
	if err := origins.Replace(next); err != nil {
		t.Fatal(err)
	}
	check := func(o *OriginSet) {
		t.Helper()
		f := &Files{Origin: "https://old.example", Origins: o}
		for _, tc := range []struct {
			origin string
			status int
		}{{"https://old.example", 204}, {"https://new.example", 204}, {"https://evil.example", 403}, {"https://NEW.example", 403}, {"null", 403}} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "https://node/api/servers/srv_x/fs/", nil)
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			f.preflight(allowedOrigin)(w, r)
			if w.Code != tc.status {
				t.Fatalf("origin %q: %d", tc.origin, w.Code)
			}
			if w.Code == 204 && w.Header().Get("Access-Control-Allow-Origin") != tc.origin {
				t.Fatal("CORS did not echo the checked origin")
			}
		}
	}
	check(origins)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	saved, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewOriginSet("https://old.example", saved.PanelOrigins)
	if err != nil {
		t.Fatal(err)
	}
	check(restarted)
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		h.handler.Origins = restarted
		conn, res, err := websocket.Dial(context.Background(), "ws://127.0.0.1:8080/api/servers/"+h.serverID+"/console", &websocket.DialOptions{HTTPClient: h.httpClient, HTTPHeader: http.Header{"Origin": []string{"https://new.example"}}})
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		auth(t, h, conn, nil)
		_ = conn.CloseNow()
	})
}

func TestReviewPublicURLOriginBounds(t *testing.T) {
	for _, list := range [][]string{{"https://2130706433"}, {"https://0177.0.0.1"}, {"https://127.1"}, {"https://[::ffff:127.0.0.1]"}, {"https://panel.example."}, {"https://Panel.example:443/"}, {"https://panel.example?"}, {"https://a.example", "https://a.example"}, make([]string, 17)} {
		if ValidPanelOrigins(list) {
			t.Fatalf("accepted unsafe list %q", list)
		}
	}
}

func FuzzPanelOrigins(f *testing.F) {
	for _, s := range []string{"https://panel.example", "https://2130706433", "https://[2001:db8::1]", "https://panel.example:443/", "https://127.0.0.1."} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ValidPanelOrigins([]string{s}) {
			o, err := NewOriginSet("https://enrolled.example", []string{s})
			if err != nil || !o.Allows(s) || o.Allows(s+"/") {
				t.Fatal("origin invariant")
			}
		}
	})
}
