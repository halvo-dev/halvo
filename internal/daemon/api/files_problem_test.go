package api

import (
	"net/http"
	"testing"
)

// GA-07: File API problems carry the same no-store header as the panel's
// problem writer and every File API success response.
func TestFilesProblemNoStore(t *testing.T) {
	h := newFilesHarness(t)
	for _, c := range []struct {
		name  string
		token string
	}{
		{"missing token", ""},
		{"validation", readToken(h)},
	} {
		res, body := h.do(http.MethodGet, "/entries?path=../..", c.token, nil)
		if res.StatusCode < 400 || res.Header.Get("Content-Type") != "application/problem+json" {
			t.Fatal(c.name, res.StatusCode, res.Header, string(body))
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal(c.name, "Cache-Control", res.Header)
		}
	}
}
