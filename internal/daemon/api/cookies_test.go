package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TASK-0258: a request from a browser that also holds panel cookies for
// the same host (panel on https://<host>, node on https://<host>:8443)
// reaches the handlers, and anything that could log a request, with only
// the daemon's own download-session cookie.
func TestStripForeignCookies(t *testing.T) {
	cases := []struct {
		name   string
		header []string
		want   []string
	}{
		{name: "no cookie", header: nil, want: nil},
		{
			name:   "panel cookies only",
			header: []string{"__Host-halvo_session=s3cr3t; __Host-halvo_wa=b1; __Host-halvo_setup=x"},
			want:   nil,
		},
		{
			name:   "panel and download cookie in one line",
			header: []string{"__Host-halvo_session=s3cr3t; __Secure-halvo_dl=dl1; __Host-halvo_oauth=o"},
			want:   []string{"__Secure-halvo_dl=dl1"},
		},
		{
			name:   "several lines and two download cookies",
			header: []string{"__Host-halvo_session=s3cr3t", "__Secure-halvo_dl=dl1; other=1", "__Secure-halvo_dl=dl2"},
			want:   []string{"__Secure-halvo_dl=dl1; __Secure-halvo_dl=dl2"},
		},
		{
			name:   "malformed pairs are dropped",
			header: []string{"garbage; =novalue; __Host-halvo_session"},
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen *http.Request
			h := StripForeignCookies(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r }))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://node1.example.com:8443/api/servers/x/console", nil)
			for _, line := range tc.header {
				req.Header.Add("Cookie", line)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if seen == nil {
				t.Fatal("handler not reached")
			}
			got := seen.Header.Values("Cookie")
			if len(got) != len(tc.want) {
				t.Fatalf("Cookie = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Cookie = %q, want %q", got, tc.want)
				}
			}
			if _, err := seen.Cookie("__Host-halvo_session"); err == nil {
				t.Fatal("panel session cookie reached the handler")
			}
		})
	}
}

// The edge filter wraps the daemon's whole composed handler (run.go serves
// Handler), so no route and no later middleware sees a panel cookie.
func TestHandlerStripsPanelCookies(t *testing.T) {
	h := Handler(NewConsole(nil, nil, "https://panel.example.com"), nil)
	f, ok := h.(*cookieFilter)
	if !ok {
		t.Fatalf("Handler returned %T, want the cookie filter at the edge", h)
	}
	if _, ok := f.next.(*http.ServeMux); !ok {
		t.Fatalf("cookie filter wraps %T, want the route mux", f.next)
	}
}

// With panel and node on one host the browser sends the panel cookies
// along with the form POST and the session GET; the download session
// still works, and only its own cookie is read.
func TestDownloadSessionWithPanelCookiesOnSameHost(t *testing.T) {
	h := newFilesHarness(t)
	h.write("world.zip", "0123456789")
	panel := func(r *http.Request) {
		r.Header.Add("Cookie", "__Host-halvo_session=s3cr3t; __Host-halvo_wa=wa")
	}
	location, cookie := h.exchange(t, "world.zip", header("Origin", "null"), panel)
	res, body := h.session(t, http.MethodGet, location, cookie, panel)
	if res.StatusCode != http.StatusOK || string(body) != "0123456789" {
		t.Fatal("GET with panel cookies", res.StatusCode, string(body))
	}
	// A panel cookie alone never opens a session.
	res, body = h.session(t, http.MethodGet, location, nil, panel)
	invalidSession(t, "panel cookies only", res, body)
}
