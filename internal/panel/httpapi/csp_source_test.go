package httpapi_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/panel/httpapi"
)

type stalledOrigins struct{ calls atomic.Int32 }

func (s *stalledOrigins) EnrolledOrigins(ctx context.Context) ([]string, error) {
	s.calls.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

type flakyOrigins struct {
	fail  atomic.Bool
	calls atomic.Int32
}

func (f *flakyOrigins) EnrolledOrigins(context.Context) ([]string, error) {
	f.calls.Add(1)
	if f.fail.Load() {
		return nil, errors.New("database unavailable")
	}
	return []string{"https://node.example"}, nil
}

// A stalled database never holds a response beyond the reload budget: the
// first response carries the base policy within CSPReloadTimeout, and
// later responses until the next refresh answer from the stored fallback
// without another lookup.
func TestCSPSourceStalledDatabase(t *testing.T) {
	t.Parallel()
	// The reload budget runs out on the fake clock, whatever else the machine does.
	synctest.Test(t, testCSPSourceStalledDatabase)
}

func testCSPSourceStalledDatabase(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	origins := &stalledOrigins{}
	src := httpapi.NewCSPSource(origins, nil, func() time.Time { return now }, nil)
	start := time.Now()
	got := src.Policy(context.Background(), true)
	if elapsed := time.Since(start); elapsed > httpapi.CSPReloadTimeout+time.Second {
		t.Fatalf("the stalled lookup held the response for %s", elapsed)
	}
	if got != httpapi.ContentSecurityPolicyWith(nil, "") {
		t.Fatalf("fallback policy %q", got)
	}
	before := origins.calls.Load()
	for range 10 {
		if src.Policy(context.Background(), true) != got {
			t.Fatal("fallback policy changed")
		}
	}
	if origins.calls.Load() != before {
		t.Fatal("a request repeated the stalled lookup before the refresh interval")
	}
}

// A failed refresh keeps the last good origins; an invalidation reloads
// on the next request; the refresh interval reloads a stale snapshot.
func TestCSPSourceRefresh(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	o := &flakyOrigins{}
	var captchaCalls atomic.Int32
	captcha := func(context.Context) (string, error) { captchaCalls.Add(1); return "turnstile", nil }
	src := httpapi.NewCSPSource(o, captcha, func() time.Time { return now }, nil)
	good := httpapi.ContentSecurityPolicyWith([]string{"https://node.example"}, "turnstile")
	if got := src.Policy(context.Background(), true); got != good {
		t.Fatalf("policy %q", got)
	}
	if got := src.Policy(context.Background(), false); got != httpapi.ContentSecurityPolicyWith([]string{"https://node.example"}, "") {
		t.Fatalf("API policy %q", got)
	}
	if o.calls.Load() != 1 || captchaCalls.Load() != 1 {
		t.Fatalf("%d origin and %d captcha lookups, want one each", o.calls.Load(), captchaCalls.Load())
	}
	o.fail.Store(true)
	now = now.Add(httpapi.CSPRefresh)
	if got := src.Policy(context.Background(), true); got != good {
		t.Fatalf("a failed refresh dropped the last good origins: %q", got)
	}
	o.fail.Store(false)
	src.Invalidate()
	if src.Policy(context.Background(), true) != good || o.calls.Load() != 3 {
		t.Fatalf("invalidation did not reload (%d lookups)", o.calls.Load())
	}
}
