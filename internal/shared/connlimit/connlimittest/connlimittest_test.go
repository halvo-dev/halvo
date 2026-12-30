package connlimittest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/halvo/halvo/internal/shared/connlimit"
)

// The helper tells a connection that a request keeps from one that makes room.
//
// Task: TASK-0738
func TestStays(t *testing.T) {
	for name, tc := range map[string]struct {
		keep func(*http.Request) bool
		want bool
	}{
		"nobody": {func(*http.Request) bool { return true }, false},
		"a node": {func(r *http.Request) bool { return connlimit.KeepForNode(r.Context()) }, true},
		"a user": {func(r *http.Request) bool { return connlimit.KeepForUser(r.Context(), "usr_a") }, true},
	} {
		c, served := New(t), false
		c.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if served = tc.keep(r); !served {
				t.Errorf("%s: the connection is closed", name)
			}
			if got := c.Stays(); got != tc.want {
				t.Errorf("%s: the connection stays: %t", name, got)
			}
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		if !served || c.Stays() {
			t.Errorf("%s: served %t, or the connection stays without a request", name, served)
		}
	}
}
