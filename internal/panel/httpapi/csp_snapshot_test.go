package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// TASK-0228 (PANEL-06): public, static and unknown-path requests do not
// read the node origins from PostgreSQL per request. The CSP comes from a
// snapshot that a node identity change invalidates, so the next response
// already lists the new origin.
func TestCSPNoPerRequestNodeLookup(t *testing.T) {
	parallelPanelTest(t)
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("csp")
	var lookups atomic.Int32
	traced := p.TracedPool(func(sql string) {
		if strings.Contains(sql, "-- name: EnrolledOrigins ") {
			lookups.Add(1)
		}
	})
	a, err := app.New(app.Options{Pool: traced, Clock: p.Clock, PublicURL: p.PublicURL, Dev: true, Signing: p.Signing})
	if err != nil {
		t.Fatal(err)
	}
	node, err := a.Infra.GetNode(context.Background(), nil, d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	csp := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		a.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		return rec.Header().Get("Content-Security-Policy")
	}
	paths := []string{"/assets/missing.js", "/no/such/page", "/api/unknown", "/health/live", "/"}
	for i := range 40 {
		path := paths[i%len(paths)]
		if c := csp(path); !strings.Contains(c, "connect-src 'self' "+node.PublicURL+" ") {
			t.Fatalf("%s: CSP %q lacks the enrolled node", path, c)
		}
	}
	if n := lookups.Load(); n > 1 {
		t.Fatalf("%d node origin lookups for 40 requests, want at most 1", n)
	}

	// A public URL change through the node service applies to the next
	// response.
	moved := "https://moved.example:8443"
	if _, _, err := a.Infra.UpdateNodeIdentity(context.Background(), d.NodeID, infra.NodeIdentity{PublicURL: &moved}); err != nil {
		t.Fatal(err)
	}
	if c := csp("/assets/missing.js"); !strings.Contains(c, "connect-src 'self' "+moved+" wss://moved.example:8443;") || strings.Contains(c, node.PublicURL) {
		t.Fatalf("CSP after the node update %q", c)
	}
}
